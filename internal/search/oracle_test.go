package search

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/idempotency"
)

// The SQL against a model: random searches of random documents, each
// answered by PostgreSQL and by this file's reading of the package's
// comments (PostgreSQL's lax jsonpath included), which must agree on the
// records found, their order, the records after one of them, and the
// documents matched.

// refDoc is a document of the model.
type refDoc struct {
	id      pgtype.UUID
	schema  string
	content any
}

// refRecord is a record of the model: a project and its documents, oldest
// first.
type refRecord struct {
	id   pgtype.UUID
	docs []refDoc
}

// The values the documents and the searches are made of.
var (
	refStrings = []string{"Login のリダイレクト", "login", "ＬＯＧＩＮ", "ﾛｸﾞｲﾝ", "ログイン修正", "abc", "Abd", "B", "a", "",
		"today", "2026-06-10T09:00:00+09:00", "2026-06-10T01:00:00Z", "2026-06-10t00:30:00.5z", "2026-13-01T00:00:00Z",
		"2026-06-10T09:00:00", "2026-06-10", "2026-06-01", "2026-02-30", "0000-01-01",
		"2026-06-10T09:00:00+20:00", "2026-06-10T09:00:00+15:59", "2026-06-10T24:00:00Z", "2026-06-10T23:59:60Z"}
	refNumbers  = []string{"0", "1", "1.0", "-2", "2.5", "10", "1e2"}
	refKeys     = []string{"title", "tags", "due", "n", "checks", "a.b", "1", "state"}
	refFields   = []string{"title", "tags", "due", "n", "checks", "checks.state", "checks.0.state", "checks.1.n", `["a.b"]`, "1", "state", "nothing.at.all"}
	refContains = []string{"login", "ログイン", "ab", "修正", "2026", "ＬＯＧ"}
	refOperands = map[valueType][]any{
		typeString:   {"B", "a", "ab", "login", "ログ"},
		typeNumber:   {json.Number("0"), json.Number("1"), json.Number("2.5"), json.Number("-1e1")},
		typeDate:     {"2026-06-01", "2026-06-10", "2026-06-11"},
		typeDateTime: {"2026-06-10T00:00:00Z", "2026-06-10T00:30:00.5Z", "2026-06-10T09:00:00+09:00", "2026-06-09T23:59:59-01:00", "2026-06-10T09:00:00+15:59"},
	}
)

func refValue(depth int) *rapid.Generator[any] {
	return rapid.Custom(func(t *rapid.T) any {
		kinds := 4
		if depth > 0 {
			kinds = 6
		}
		switch rapid.IntRange(0, kinds-1).Draw(t, "kind") {
		case 0:
			return rapid.SampledFrom(refStrings).Draw(t, "string")
		case 1:
			return json.Number(rapid.SampledFrom(refNumbers).Draw(t, "number"))
		case 2:
			return rapid.SampledFrom([]any{true, false, nil}).Draw(t, "literal")
		case 3:
			return rapid.SampledFrom(refStrings).Draw(t, "string")
		case 4:
			return rapid.SliceOfN(refValue(depth-1), 0, 3).Draw(t, "array")
		}
		return refObject(depth-1).Draw(t, "object")
	})
}

func refObject(depth int) *rapid.Generator[any] {
	return rapid.Custom(func(t *rapid.T) any {
		o := map[string]any{}
		for _, k := range rapid.SliceOfNDistinct(rapid.SampledFrom(refKeys), 0, 4, rapid.ID).Draw(t, "keys") {
			o[k] = refValue(depth).Draw(t, k)
		}
		return o
	})
}

// refNode is a random condition, at most depth deep, in sc.
func refNode(depth int, sc scope) *rapid.Generator[any] {
	return rapid.Custom(func(t *rapid.T) any {
		if depth <= 1 || rapid.Bool().Draw(t, "leaf") {
			return refLeaf(depth, sc).Draw(t, "leaf")
		}
		child := refNode(depth-1, sc)
		switch rapid.IntRange(0, 3).Draw(t, "group") {
		case 0:
			return map[string]any{"and": rapid.SliceOfN(child, 1, 3).Draw(t, "and")}
		case 1:
			return map[string]any{"or": rapid.SliceOfN(child, 1, 3).Draw(t, "or")}
		case 2:
			return map[string]any{"not": child.Draw(t, "not")}
		}
		if sc == inElement {
			return map[string]any{"not": child.Draw(t, "not")}
		}
		return map[string]any{"same_document": refNode(depth-1, inDocument).Draw(t, "same_document")}
	})
}

func refLeaf(depth int, sc scope) *rapid.Generator[any] {
	return rapid.Custom(func(t *rapid.T) any {
		field := rapid.SampledFrom(refFields).Draw(t, "field")
		switch rapid.IntRange(0, 6).Draw(t, "op") {
		case 0:
			return map[string]any{"field": field, "eq": refValue(1).Draw(t, "eq")}
		case 1:
			return map[string]any{"field": field, "contains": rapid.SampledFrom(refContains).Draw(t, "contains")}
		case 2:
			return map[string]any{"field": field, "exists": true}
		case 3:
			if sc != inElement {
				return map[string]any{"schema": rapid.SampledFrom(refSchemas).Draw(t, "schema")}
			}
		case 4:
			if depth > 1 {
				return map[string]any{"field": field, "elem_match": refNode(depth-1, inElement).Draw(t, "elem_match")}
			}
		}
		return refRange(field).Draw(t, "range")
	})
}

// refRange is a random range condition on field.
func refRange(field string) *rapid.Generator[any] {
	return rapid.Custom(func(t *rapid.T) any {
		typ := rapid.SampledFrom(types).Draw(t, "type")
		lower := rapid.SampledFrom([]string{"", "gt", "gte"}).Draw(t, "lower")
		upper := rapid.SampledFrom([]string{"lt", "lte", ""}).Draw(t, "upper")
		if lower == "" && upper == "" {
			upper = "lt"
		}
		bounds := map[string]any{}
		for _, name := range []string{lower, upper} {
			if name != "" {
				bounds[name] = rapid.SampledFrom(refOperands[typ]).Draw(t, name)
			}
		}
		return map[string]any{"field": field, string(typ): bounds}
	})
}

var refSchemas = []string{"01a25aed-0000-7000-8000-000000000001", "01a25aed-0000-7000-8000-000000000002"}

// refSort is a random sort.
var refSort = rapid.Custom(func(t *rapid.T) any {
	keys := []any{}
	for range rapid.IntRange(0, 2).Draw(t, "keys") {
		order := rapid.SampledFrom([]string{"asc", "desc"}).Draw(t, "order")
		keys = append(keys, map[string]any{"field": rapid.SampledFrom(refFields).Draw(t, "field"), string(rapid.SampledFrom(types).Draw(t, "type")): order})
	}
	return keys
})

// refScene writes random records, and is the model of them.
func refScene(t *testing.T) (*pgxpool.Pool, []refRecord) {
	pool, err := pgxpool.New(t.Context(), dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	clock := time.Now().Add(-time.Hour)
	next := func() pgtype.UUID {
		clock = clock.Add(time.Millisecond)
		return id.V7(clock)
	}
	for _, s := range refSchemas {
		exec(t, pool, `INSERT INTO content_schemas (id, target, schema) VALUES ($1, 'project', '{}')`, s)
	}
	var records []refRecord
	for i := range 24 {
		r := refRecord{id: next()}
		exec(t, pool, "INSERT INTO projects (id) VALUES ($1)", r.id)
		for j := range i % 5 {
			content := refObject(2).Example(i*10 + j)
			d := refDoc{id: next(), schema: refSchemas[(i+j)%2], content: content}
			raw, _ := json.Marshal(content)
			exec(t, pool, "INSERT INTO documents (id, schema_id, content) VALUES ($1, $2, $3)", d.id, d.schema, string(raw))
			exec(t, pool, "INSERT INTO project_documents VALUES ($1, $2)", r.id, d.id)
			r.docs = append(r.docs, d)
		}
		records = append(records, r)
	}
	return pool, records
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

var refTarget = Target{Link: "project_documents", Column: "project_id"}

func TestTheSQLAgreesWithTheModel(t *testing.T) {
	pool, records := refScene(t)
	rapid.Check(t, func(rt *rapid.T) {
		raw, _ := json.Marshal(map[string]any{"query": refNode(4, inRecord).Draw(rt, "query"), "sort": refSort.Draw(rt, "sort")})
		refAgree(rt, pool, records, raw, records[rapid.IntRange(0, len(records)-1).Draw(rt, "anchor")])
	})
}

// Searches of each kind of condition, nested in each scope, and sorts of
// each type both ways, agree with the model whatever the random ones draw.
func TestTheSQLAgreesWithTheModelOnExamples(t *testing.T) {
	pool, records := refScene(t)
	schema := `{"schema": "` + refSchemas[0] + `"}`
	for i, raw := range []string{
		`{"query": {"same_document": {"and": [` + schema + `, {"field": "title", "contains": "login"}]}}}`,
		`{"query": {"and": [{"field": "title", "exists": true}, {"same_document": {"same_document": {"field": "tags", "eq": "a"}}}]}}`,
		`{"query": {"same_document": {"or": [{"not": ` + schema + `}, {"field": "n", "number": {"gt": 0}}]}}}`,
		`{"query": {"field": "checks", "elem_match": {"and": [{"field": "state", "exists": true}, {"or": [{"field": "n", "eq": 1}, {"not": {"field": "n", "exists": true}}]}]}}}`,
		`{"query": {"field": "checks", "elem_match": {"field": "checks", "elem_match": {"field": "state", "contains": "ab"}}}}`,
		`{"query": {"or": [{"field": "checks.0.state", "string": {"gt": "a"}}, {"field": "1", "eq": true}]}, "sort": [{"field": "title", "string": "desc"}, {"field": "n", "number": "asc"}]}`,
		`{"query": {"not": {"field": "due", "date": {"gt": "2026-06-01", "lte": "2026-06-10"}}}, "sort": [{"field": "due", "date": "asc"}, {"field": "due", "date-time": "desc"}]}`,
		`{"sort": [{"field": "due", "date-time": "asc"}, {"field": "due", "date": "desc"}, {"field": "n", "number": "desc"}, {"field": "title", "string": "asc"}]}`,
		wholeArray(t, records),
	} {
		refAgree(t, pool, records, []byte(raw), records[i*3%len(records)])
	}
}

// wholeArray is a search for the first array that a document holds at the
// root's keys, by eq: an array equals the whole array, and not only an
// element.
func wholeArray(t *testing.T, records []refRecord) string {
	for _, r := range records {
		for _, d := range r.docs {
			if raw, ok := arrayAt(d.content.(map[string]any)); ok {
				return raw
			}
		}
	}
	t.Fatal("no document holds an array")
	return ""
}

// arrayAt is the search by eq for the first array that content holds at
// one of refKeys.
func arrayAt(content map[string]any) (string, bool) {
	for _, k := range refKeys {
		if a, ok := content[k].([]any); ok && len(a) > 0 {
			key, _ := json.Marshal(k)
			raw, _ := json.Marshal(map[string]any{"query": map[string]any{"field": "[" + string(key) + "]", "eq": a}})
			return string(raw), true
		}
	}
	return "", false
}

// tester is a test: a testing.T or a rapid.T.
type tester interface {
	Fatalf(format string, args ...any)
	Context() context.Context
}

// refAgree fails the test unless the SQL and the model agree on the search
// raw: on what it finds, what comes after anchor, and what matched.
func refAgree(t tester, pool *pgxpool.Pool, records []refRecord, raw []byte, anchor refRecord) {
	body, _ := idempotency.Parse(raw)
	s, err := Parse(body.(map[string]any)["query"], body.(map[string]any)["sort"])
	if err != nil {
		t.Fatalf("Parse(%s): %v", raw, err)
	}
	want := s.refFind(records)
	agree(t, string(raw)+" found", s.find(t, pool, pgtype.UUID{}), want)
	after := slices.DeleteFunc(slices.Clone(want), func(r pgtype.UUID) bool { return s.refCompare(s.refRecord(records, r), anchor) <= 0 })
	agree(t, string(raw)+" after "+anchor.id.String()+" found", s.find(t, pool, anchor.id), after)
	agree(t, string(raw)+" matched", s.matched(t, pool), s.refMatched(records))
}

// agree fails the test unless the SQL's ids are the model's.
func agree(t tester, what string, got, want []pgtype.UUID) {
	if !slices.Equal(got, want) {
		t.Fatalf("%s\n%v\nwant\n%v", what, got, want)
	}
}

// find is what the SQL finds, after the record anchor when it is Valid.
func (s *Search) find(t tester, pool *pgxpool.Pool, anchor pgtype.UUID) []pgtype.UUID {
	a := &Args{}
	keys := s.Keys(refTarget, "x.id", a)
	cols := make([]string, len(keys))
	from := "projects AS x"
	for i, k := range keys {
		cols[i] = fmt.Sprintf("(%s)", k)
	}
	where := s.Where(refTarget, "x.id", a)
	if anchor.Valid {
		ref := a.Add(anchor) + "::uuid"
		where += " AND " + s.After(cols, s.Keys(refTarget, ref, a), "x.id", ref)
	}
	return ids(t, pool, fmt.Sprintf("SELECT x.id FROM %s WHERE %s ORDER BY %s", from, where, s.Order(cols, "x.id")), a)
}

// matched are the documents the SQL says matched.
func (s *Search) matched(t tester, pool *pgxpool.Pool) []pgtype.UUID {
	a := &Args{}
	return ids(t, pool, "SELECT d.id FROM documents AS d WHERE "+s.Matched("d", a)+" ORDER BY d.id", a)
}

func ids(t tester, pool *pgxpool.Pool, sql string, a *Args) []pgtype.UUID {
	rows, err := pool.Query(t.Context(), sql, a.Values()...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer rows.Close()
	found := []pgtype.UUID{}
	for rows.Next() {
		var u pgtype.UUID
		if err := rows.Scan(&u); err != nil {
			t.Fatalf("%v", err)
		}
		found = append(found, u)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return found
}

// refFind is what the model finds, in order.
func (s *Search) refFind(records []refRecord) []pgtype.UUID {
	var found []refRecord
	for _, r := range records {
		if s.root == nil || refRecordMeets(s.root, r) {
			found = append(found, r)
		}
	}
	slices.SortFunc(found, s.refCompare)
	out := []pgtype.UUID{}
	for _, r := range found {
		out = append(out, r.id)
	}
	return out
}

func (s *Search) refRecord(records []refRecord, u pgtype.UUID) refRecord {
	i := slices.IndexFunc(records, func(r refRecord) bool { return r.id == u })
	return records[i]
}

// refCompare orders two records as the sort does.
func (s *Search) refCompare(a, b refRecord) int {
	for _, k := range s.keys {
		x, y := refKey(k, a), refKey(k, b)
		if c := refCompareKeys(x, y, k.desc); c != 0 {
			return c
		}
	}
	return slices.Compare(a.id.Bytes[:], b.id.Bytes[:])
}

// refCompareKeys orders two sort values; nil (none) last either way.
func refCompareKeys(x, y any, desc bool) int {
	switch {
	case x == nil && y == nil:
		return 0
	case x == nil:
		return 1
	case y == nil:
		return -1
	}
	if desc {
		return -refCmp(x, y)
	}
	return refCmp(x, y)
}

// refKey is a record's sort value: of its latest document with a value of
// the type, the least (asc) or greatest (desc) one.
func refKey(k key, r refRecord) any {
	for i := len(r.docs) - 1; i >= 0; i-- {
		var best any
		for _, v := range refValues(r.docs[i].content, k.field, true) {
			x := refTyped(k.typ, v)
			if x != nil && (best == nil || (refCmp(x, best) < 0) != k.desc) {
				best = x
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

func refCmp(x, y any) int {
	switch x := x.(type) {
	case string:
		return strings.Compare(x, y.(string))
	case *big.Rat:
		return x.Cmp(y.(*big.Rat))
	}
	return x.(time.Time).Compare(y.(time.Time))
}

// refTyped is v as typ, or nil.
func refTyped(typ valueType, v any) any {
	if typ == typeNumber {
		n, ok := v.(json.Number)
		if !ok {
			return nil
		}
		r, _ := new(big.Rat).SetString(string(n))
		return r
	}
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return refTypedString(typ, s)
}

func refTypedString(typ valueType, s string) any {
	if typ == typeString {
		return s
	}
	shape, layout := dateShape, time.DateOnly
	if typ == typeDateTime {
		shape, layout = dateTimeShape, time.RFC3339Nano
	}
	parsed, err := time.Parse(layout, strings.ToUpper(s))
	if !shape.MatchString(s) || err != nil || parsed.Year() < 1 {
		return nil
	}
	return parsed
}

// refValues are the values the path reads from content, as PostgreSQL's
// lax jsonpath reads them; elements reads an array's elements.
func refValues(content any, p path, elements bool) []any {
	items := []any{content}
	for _, seg := range p {
		items = refStep(items, seg)
	}
	if !elements {
		return items
	}
	var out []any
	for _, item := range items {
		if a, ok := item.([]any); ok {
			out = append(out, a...)
		} else {
			out = append(out, item)
		}
	}
	return out
}

// refStep is the values seg reads from items: each one's member, and its
// element when seg is a position.
func refStep(items []any, seg segment) []any {
	var next []any
	for _, item := range items {
		next = append(next, refMember(item, seg.name)...)
		if seg.position {
			i, _ := strconv.Atoi(seg.name)
			next = append(next, refIndex(item, i)...)
		}
	}
	return next
}

// refMember is an object's member, or that of each object an array holds.
func refMember(item any, name string) []any {
	var out []any
	objects := []any{item}
	if a, ok := item.([]any); ok {
		objects = a
	}
	for _, o := range objects {
		if m, ok := o.(map[string]any); ok {
			if v, ok := m[name]; ok {
				out = append(out, v)
			}
		}
	}
	return out
}

// refIndex is an array's element i; a value that is not an array is its
// own element 0.
func refIndex(item any, i int) []any {
	a, ok := item.([]any)
	if !ok {
		a = []any{item}
	}
	if i < len(a) {
		return []any{a[i]}
	}
	return nil
}

func refRecordMeets(n *node, r refRecord) bool {
	switch n.kind {
	case kindAnd:
		return refAll(n.nodes, func(c *node) bool { return refRecordMeets(c, r) })
	case kindOr:
		return refAny(n.nodes, func(c *node) bool { return refRecordMeets(c, r) })
	case kindNot:
		return !refRecordMeets(n.nodes[0], r)
	case kindSameDocument:
		n = n.nodes[0]
	}
	return slices.ContainsFunc(r.docs, func(d refDoc) bool { return refMeets(n, d.content, d.schema) })
}

func refAll(nodes []*node, meets func(*node) bool) bool {
	for _, c := range nodes {
		if !meets(c) {
			return false
		}
	}
	return true
}

func refAny(nodes []*node, meets func(*node) bool) bool {
	return slices.ContainsFunc(nodes, meets)
}

// refMeets says whether a document (or an element, whose schema is "")
// meets n.
func refMeets(n *node, content any, schema string) bool {
	switch n.kind {
	case kindAnd:
		return refAll(n.nodes, func(c *node) bool { return refMeets(c, content, schema) })
	case kindOr:
		return refAny(n.nodes, func(c *node) bool { return refMeets(c, content, schema) })
	case kindNot:
		return !refMeets(n.nodes[0], content, schema)
	case kindSameDocument:
		return refMeets(n.nodes[0], content, schema)
	case kindSchema:
		return schema == n.schema
	}
	return refField(n.field, n.op, content)
}

func refField(f path, o op, content any) bool {
	switch o.kind {
	case opExists:
		return len(refValues(content, f, false)) > 0
	case opEq:
		var want any
		_ = json.Unmarshal([]byte(o.value), &want)
		values := append(refValues(content, f, false), refValues(content, f, true)...)
		return slices.ContainsFunc(values, func(v any) bool { return refEqual(v, refNumbers2(want)) })
	case opContains:
		return slices.ContainsFunc(refValues(content, f, true), func(v any) bool {
			s, ok := v.(string)
			return ok && strings.Contains(refFold(s), refFold(o.value))
		})
	case opElemMatch:
		return slices.ContainsFunc(refValues(content, f, true), func(v any) bool { return refMeets(o.elem, v, "") })
	}
	return slices.ContainsFunc(refValues(content, f, true), func(v any) bool { return refInRange(o, v) })
}

func refInRange(o op, v any) bool {
	x := refTyped(o.typ, v)
	if x == nil {
		return false
	}
	for _, b := range o.bounds {
		bound := refTyped(o.typ, b.value)
		if o.typ == typeNumber {
			bound = refTyped(o.typ, json.Number(b.value))
		}
		c := refCmp(x, bound)
		if !map[string]bool{">": c > 0, ">=": c >= 0, "<": c < 0, "<=": c <= 0}[b.cmp] {
			return false
		}
	}
	return true
}

func refFold(s string) string {
	return cases.Fold().String(norm.NFKC.String(s))
}

// refNumbers2 is v with its float64 numbers as json.Number, as the
// documents hold them.
func refNumbers2(v any) any {
	raw, _ := json.Marshal(v)
	parsed, _ := idempotency.Parse(raw)
	return parsed
}

// refEqual is jsonb's equality: numbers by value.
func refEqual(x, y any) bool {
	switch x := x.(type) {
	case json.Number:
		n, ok := y.(json.Number)
		return ok && refTyped(typeNumber, x).(*big.Rat).Cmp(refTyped(typeNumber, n).(*big.Rat)) == 0
	case []any:
		a, ok := y.([]any)
		return ok && len(a) == len(x) && refAllPairs(len(x), func(i int) bool { return refEqual(x[i], a[i]) })
	case map[string]any:
		m, ok := y.(map[string]any)
		return ok && len(m) == len(x) && refAllKeys(x, m)
	}
	return x == y
}

func refAllPairs(n int, equal func(int) bool) bool {
	for i := range n {
		if !equal(i) {
			return false
		}
	}
	return true
}

func refAllKeys(x, y map[string]any) bool {
	for k, v := range x {
		w, ok := y[k]
		if !ok || !refEqual(v, w) {
			return false
		}
	}
	return true
}

// refMatched are the documents the model says matched.
func (s *Search) refMatched(records []refRecord) []pgtype.UUID {
	positive := refPositive(s.root)
	out := []pgtype.UUID{}
	for _, r := range records {
		for _, d := range r.docs {
			if refAny(positive, func(n *node) bool { return refMeets(n, d.content, d.schema) }) {
				out = append(out, d.id)
			}
		}
	}
	slices.SortFunc(out, func(a, b pgtype.UUID) int { return cmp.Compare(string(a.Bytes[:]), string(b.Bytes[:])) })
	return out
}

// refPositive are the conditions of n outside and, or, and any not.
func refPositive(n *node) []*node {
	if n == nil || n.kind == kindNot {
		return nil
	}
	if n.kind != kindAnd && n.kind != kindOr {
		return []*node{n}
	}
	var positive []*node
	for _, c := range n.nodes {
		positive = append(positive, refPositive(c)...)
	}
	return positive
}
