// Package search reads a search of records by their documents, the query
// and the sort of a POST .../search body, and writes it as SQL.
//
// A query is a tree. A field condition names a field of a document by its
// dot path and says what its value is; a schema condition says which
// content schema the document follows. A record meets a condition when one
// of its documents does, any document for each condition: the conditions
// of an and may be met by different documents. same_document makes one
// document meet every condition inside it, and elem_match one element of an
// array. not holds when no document, or that document, meets the condition.
//
// A sort key names a field and a type. A record's value is the field's
// value, of that type, in its latest document (greatest id) that has one;
// an array's least element ascending, its greatest descending. A record
// without a value comes last; records with the same values go by id.
package search

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/problem"
)

// The limits of a search.
const (
	// MaxConditions is the most conditions a query has, groups counted.
	MaxConditions = 100
	// MaxDepth is how deep a query's conditions nest: the root is 1.
	MaxDepth = 8
	// MaxSortKeys is the most keys a sort has.
	MaxSortKeys = 5
)

// Search is a query and a sort, read and checked.
type Search struct {
	root *node // nil: every record
	keys []key
	// canonical is the query and the sort as JSON, for Digest.
	canonical []byte
}

type kind int

const (
	kindAnd kind = iota
	kindOr
	kindNot
	kindSameDocument
	kindSchema
	kindField
)

// node is a condition. and and or have nodes; not and same_document have
// one; a schema condition has schema; a field condition has field and op.
type node struct {
	kind   kind
	nodes  []*node
	schema string
	field  path
	op     op
}

type opKind int

const (
	opEq opKind = iota
	opContains
	opExists
	opRange
	opElemMatch
)

// op is what a field condition says of its field's value.
type op struct {
	kind opKind
	// value is eq's operand as JSON, or contains' string.
	value  string
	typ    valueType
	bounds []bound
	elem   *node
}

// bound is one side of a range: its comparison and its operand as text.
type bound struct {
	cmp   string
	value string
}

// valueType is a type a range or a sort compares values as.
type valueType string

const (
	typeString   valueType = "string"
	typeNumber   valueType = "number"
	typeDate     valueType = "date"
	typeDateTime valueType = "date-time"
)

var types = []valueType{typeString, typeNumber, typeDate, typeDateTime}

// key is a sort key.
type key struct {
	field path
	typ   valueType
	desc  bool
}

// Parse reads a search: query and sort are the body's members as
// idempotency.Parse reads JSON (nil when absent). A refusal is a 400:
// BAD_SEARCH, or TOO_MANY_CONDITIONS.
func Parse(query, sort any) (*Search, error) {
	s := &Search{}
	if query != nil {
		p := parser{}
		root, err := p.node(query, "query", 1, inRecord)
		if err != nil {
			return nil, err
		}
		s.root = root
	}
	keys, err := parseSort(sort)
	if err != nil {
		return nil, err
	}
	s.keys = keys
	s.canonical, _ = json.Marshal([]any{query, sort}) // JSON values: never fails
	return s, nil
}

// Digest is a digest of the search with more, which names what else the
// search reads (its kind of record, its project): a page token carries it,
// so a token is used with the search it came from only.
func (s *Search) Digest(more ...string) [8]byte {
	h := sha256.New()
	h.Write(s.canonical)
	for _, m := range more {
		h.Write([]byte{0})
		h.Write([]byte(m))
	}
	return [8]byte(h.Sum(nil))
}

// scope is where a condition stands: in a record (any document), in one
// document, or in one element of an array.
type scope int

const (
	inRecord scope = iota
	inDocument
	inElement
)

// parser reads a query's conditions and counts them.
type parser struct {
	count int
}

func refuse(at, format string, args ...any) error {
	return problem.Invalid("BAD_SEARCH", "%s: %s", at, fmt.Sprintf(format, args...))
}

// groups are the members that make a condition a group, and the members
// of a field condition's operators.
var (
	groups    = []string{"and", "or", "not", "same_document"}
	operators = []string{"eq", "contains", "exists", "string", "number", "date", "date-time", "elem_match"}
)

// node reads the condition v at at, depth deep, in sc.
func (p *parser) node(v any, at string, depth int, sc scope) (*node, error) {
	o, err := p.condition(v, at, depth)
	if err != nil {
		return nil, err
	}
	if name, member, ok := groupOf(o); ok {
		if len(o) != 1 {
			return nil, refuse(at, "%s is the condition's only member", name)
		}
		return p.group(name, member, at+"."+name, depth, sc)
	}
	if schema, ok := o["schema"]; ok {
		return p.schema(o, schema, at, sc)
	}
	if _, ok := o["field"]; ok {
		return p.field(o, at, depth)
	}
	return nil, refuse(at, "a condition has and, or, not, same_document, schema or field")
}

// condition counts the condition v at at, depth deep, and is its object.
func (p *parser) condition(v any, at string, depth int) (map[string]any, error) {
	p.count++
	if p.count > MaxConditions {
		return nil, problem.Invalid("TOO_MANY_CONDITIONS", "a query has at most %d conditions", MaxConditions)
	}
	if depth > MaxDepth {
		return nil, refuse(at, "conditions nest at most %d deep", MaxDepth)
	}
	o, ok := v.(map[string]any)
	if !ok {
		return nil, refuse(at, "a condition is an object")
	}
	return o, nil
}

// groupOf is the group o is, its name and member, if it is one.
func groupOf(o map[string]any) (string, any, bool) {
	for _, name := range groups {
		if member, ok := o[name]; ok {
			return name, member, true
		}
	}
	return "", nil, false
}

var groupKinds = map[string]kind{"and": kindAnd, "or": kindOr, "not": kindNot, "same_document": kindSameDocument}

// group reads a group's member v.
func (p *parser) group(name string, v any, at string, depth int, sc scope) (*node, error) {
	n := &node{kind: groupKinds[name]}
	if n.kind == kindSameDocument {
		if sc == inElement {
			return nil, refuse(at, "same_document is not inside elem_match")
		}
		sc = inDocument
	}
	items, places, err := groupItems(n.kind, name, v, at)
	for i := 0; err == nil && i < len(items); i++ {
		var c *node
		c, err = p.node(items[i], places[i], depth+1, sc)
		n.nodes = append(n.nodes, c)
	}
	if err != nil {
		return nil, err
	}
	return n, nil
}

// groupItems are the conditions of a group of kind k, and where each is:
// and and or have an array of them, not and same_document one.
func groupItems(k kind, name string, v any, at string) ([]any, []string, error) {
	if k != kindAnd && k != kindOr {
		return []any{v}, []string{at}, nil
	}
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, nil, refuse(at, "%s is an array of at least one condition", name)
	}
	places := make([]string, len(list))
	for i := range list {
		places[i] = fmt.Sprintf("%s[%d]", at, i)
	}
	return list, places, nil
}

// schema reads a schema condition.
func (p *parser) schema(o map[string]any, v any, at string, sc scope) (*node, error) {
	if len(o) != 1 {
		return nil, refuse(at, "schema is the condition's only member")
	}
	if sc == inElement {
		return nil, refuse(at, "a schema condition is not inside elem_match")
	}
	s, _ := v.(string)
	u, ok := id.Parse(s)
	if !ok {
		return nil, refuse(at+".schema", "a content schema's id is a UUID")
	}
	return &node{kind: kindSchema, schema: u.String()}, nil
}

// field reads a field condition: field and one operator.
func (p *parser) field(o map[string]any, at string, depth int) (*node, error) {
	name, _ := o["field"].(string)
	f, err := parsePath(name)
	if err != nil {
		return nil, refuse(at+".field", "%v", err)
	}
	var ops []string
	for member := range o {
		if member != "field" {
			ops = append(ops, member)
		}
	}
	if len(ops) != 1 || !slices.Contains(operators, ops[0]) {
		return nil, refuse(at, "a field condition has field and one of %s", strings.Join(operators, ", "))
	}
	n := &node{kind: kindField, field: f}
	n.op, err = p.operator(ops[0], o[ops[0]], at+"."+ops[0], depth)
	return n, err
}

// operator reads a field condition's operator name and its operand v.
func (p *parser) operator(name string, v any, at string, depth int) (op, error) {
	switch name {
	case "eq":
		value, _ := json.Marshal(v) // a JSON value: never fails
		return op{kind: opEq, value: string(value)}, nil
	case "contains":
		s, ok := v.(string)
		if !ok || s == "" {
			return op{}, refuse(at, "contains is a string of at least one character")
		}
		return op{kind: opContains, value: s}, nil
	case "exists":
		if v != true {
			return op{}, refuse(at, "exists is true; use not for a field that is absent")
		}
		return op{kind: opExists}, nil
	case "elem_match":
		elem, err := p.node(v, at, depth+1, inElement)
		return op{kind: opElemMatch, elem: elem}, err
	}
	return parseRange(valueType(name), v, at)
}

// comparisons are a range's members, and their SQL.
var comparisons = map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}

// parseRange reads a range of typ: one or two of gt, gte, lt, lte, at most
// one lower and one upper.
func parseRange(typ valueType, v any, at string) (op, error) {
	o, ok := v.(map[string]any)
	if !ok || len(o) == 0 {
		return op{}, refuse(at, "a range is an object of gt, gte, lt or lte")
	}
	if (o["gt"] != nil && o["gte"] != nil) || (o["lt"] != nil && o["lte"] != nil) {
		return op{}, refuse(at, "a range has at most one of gt and gte, and one of lt and lte")
	}
	bounds, err := rangeBounds(typ, o, at)
	if err == nil && len(bounds) != len(o) {
		err = refuse(at, "a range is an object of gt, gte, lt or lte")
	}
	return op{kind: opRange, typ: typ, bounds: bounds}, err
}

// rangeBounds are the bounds of a range of typ, o.
func rangeBounds(typ valueType, o map[string]any, at string) ([]bound, error) {
	var bounds []bound
	for _, name := range []string{"gt", "gte", "lt", "lte"} {
		operand, ok := o[name]
		if !ok {
			continue
		}
		text, err := operandOf(typ, operand)
		if err != nil {
			return nil, refuse(at+"."+name, "%v", err)
		}
		bounds = append(bounds, bound{comparisons[name], text})
	}
	return bounds, nil
}

var (
	dateShape = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	// dateTimeShape is RFC 3339's date-time but a leap second, with an
	// offset PostgreSQL takes: within 15:59 either way.
	dateTimeShape = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt]([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]+)?([Zz]|[+-](0[0-9]|1[0-5]):[0-5][0-9])$`)
)

// operandOf is v, an operand of a range of typ, as text, or why it is not
// one: a string; a number; a date (RFC 3339 full-date); a date-time (RFC
// 3339, with an offset within 15:59, no leap second). PostgreSQL has no
// year 0, so a date is from year 1.
func operandOf(typ valueType, v any) (string, error) {
	if typ == typeNumber {
		n, ok := v.(json.Number)
		if !ok {
			return "", fmt.Errorf("a number range's operand is a number")
		}
		return string(n), nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("a %s range's operand is a string", typ)
	}
	if typ == typeDate && !validTime(dateShape, time.DateOnly, s) {
		return "", fmt.Errorf("%q is not a date such as 2026-06-10", s)
	}
	if typ == typeDateTime && !validTime(dateTimeShape, time.RFC3339Nano, strings.ToUpper(s)) {
		return "", fmt.Errorf("%q is not a date-time such as 2026-06-10T09:00:00+09:00, with an offset within 15:59", s)
	}
	return s, nil
}

// validTime says whether s has shape and is a time layout reads, from year 1.
func validTime(shape *regexp.Regexp, layout, s string) bool {
	t, err := time.Parse(layout, s)
	return shape.MatchString(s) && err == nil && t.Year() >= 1
}

// parseSort reads a sort: an array of at most MaxSortKeys keys, each a
// field and its type, whose value is asc or desc.
func parseSort(v any) ([]key, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, refuse("sort", "a sort is an array of keys")
	}
	if len(list) > MaxSortKeys {
		return nil, refuse("sort", "a sort has at most %d keys", MaxSortKeys)
	}
	keys := make([]key, len(list))
	for i, item := range list {
		k, err := sortKey(item, fmt.Sprintf("sort[%d]", i))
		if err != nil {
			return nil, err
		}
		keys[i] = k
	}
	return keys, nil
}

// sortKey reads a sort key: {"field": f, <type>: "asc" or "desc"}.
func sortKey(v any, at string) (key, error) {
	o, _ := v.(map[string]any)
	name, _ := o["field"].(string)
	f, err := parsePath(name)
	if err != nil {
		return key{}, refuse(at+".field", "%v", err)
	}
	for _, typ := range types {
		order, ok := o[string(typ)]
		if ok && len(o) == 2 && (order == "asc" || order == "desc") {
			return key{field: f, typ: typ, desc: order == "desc"}, nil
		}
	}
	return key{}, refuse(at, `a sort key has field and a type (string, number, date or date-time) whose value is "asc" or "desc"`)
}
