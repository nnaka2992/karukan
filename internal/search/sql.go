package search

import (
	"fmt"
	"strconv"
	"strings"
)

// The SQL of a search. Every value a client sent is an argument: a field's
// jsonpath, an operand, an id. The SQL text holds only what this package
// writes. A cast happens only on a value already checked to read as its
// type (CASE: SQL does not order the operands of AND), so no stored value
// stops a search.

// Target is where a kind of record's documents are attached: the table
// and its column of the record's id.
type Target struct {
	Link   string
	Column string
}

// Args are a statement's arguments, each sent as text.
type Args struct {
	values []any
}

// Add appends v and is its placeholder.
func (a *Args) Add(v any) string {
	a.values = append(a.values, v)
	return "$" + strconv.Itoa(len(a.values))
}

// Values are the arguments, in their placeholders' order.
func (a *Args) Values() []any {
	return a.values
}

// gen writes the SQL of a search. Its aliases are prefix and a number, so
// two parts of one statement written with different prefixes never share
// one.
type gen struct {
	args   *Args
	target Target
	prefix string
	n      int
}

func (g *gen) alias() string {
	g.n++
	return g.prefix + strconv.Itoa(g.n)
}

// document is a document a condition reads: its content and its
// schema_id, as SQL. An element of an array has no schema_id.
type document struct {
	content string
	schema  string
}

// Where is the condition a record meets, rec being its id as SQL; true with
// no query.
func (s *Search) Where(t Target, rec string, a *Args) string {
	if s.root == nil {
		return "true"
	}
	g := &gen{args: a, target: t, prefix: "w"}
	return g.record(s.root, rec)
}

// Matched is the condition a document meets when it meets a condition of
// the query outside any not, or a same_document group outside any not; d
// is the document's alias. It is false with no query.
func (s *Search) Matched(d string, a *Args) string {
	g := &gen{args: a, prefix: "m"}
	var preds []string
	var walk func(n *node)
	walk = func(n *node) {
		switch n.kind {
		case kindAnd, kindOr:
			for _, c := range n.nodes {
				walk(c)
			}
		case kindNot:
		case kindSameDocument:
			preds = append(preds, g.document(n.nodes[0], document{d + ".content", d + ".schema_id"}))
		default:
			preds = append(preds, g.document(n, document{d + ".content", d + ".schema_id"}))
		}
	}
	if s.root != nil {
		walk(s.root)
	}
	if len(preds) == 0 {
		return "false"
	}
	return "(" + strings.Join(preds, " OR ") + ")"
}

// record is the condition n of a record.
func (g *gen) record(n *node, rec string) string {
	switch n.kind {
	case kindAnd:
		return g.join(n.nodes, " AND ", func(c *node) string { return g.record(c, rec) })
	case kindOr:
		return g.join(n.nodes, " OR ", func(c *node) string { return g.record(c, rec) })
	case kindNot:
		return "NOT " + g.record(n.nodes[0], rec)
	case kindSameDocument:
		n = n.nodes[0]
	}
	l, d := g.alias(), g.alias()
	return fmt.Sprintf("EXISTS (SELECT FROM %s AS %s JOIN documents AS %s ON %s.id = %s.document_id WHERE %s.%s = %s AND %s)",
		g.target.Link, l, d, d, l, l, g.target.Column, rec, g.document(n, document{d + ".content", d + ".schema_id"}))
}

// join is the conditions of nodes, as each makes them, joined by op.
func (g *gen) join(nodes []*node, op string, each func(*node) string) string {
	parts := make([]string, len(nodes))
	for i, c := range nodes {
		parts[i] = each(c)
	}
	return "(" + strings.Join(parts, op) + ")"
}

// document is the condition n of one document, or of one element.
func (g *gen) document(n *node, d document) string {
	switch n.kind {
	case kindAnd:
		return g.join(n.nodes, " AND ", func(c *node) string { return g.document(c, d) })
	case kindOr:
		return g.join(n.nodes, " OR ", func(c *node) string { return g.document(c, d) })
	case kindNot:
		return "NOT " + g.document(n.nodes[0], d)
	case kindSameDocument:
		return g.document(n.nodes[0], d)
	case kindSchema:
		return "(" + d.schema + " = " + g.args.Add(n.schema) + "::uuid)"
	}
	return g.field(n.field, n.op, d.content)
}

// field is the condition o of the field f of content (jsonb, as SQL).
func (g *gen) field(f path, o op, content string) string {
	if o.kind == opExists {
		var parts []string
		for _, p := range f.jsonpaths(false) {
			parts = append(parts, fmt.Sprintf("jsonb_path_exists(%s, %s::text::jsonpath)", content, g.args.Add(p)))
		}
		return "(" + strings.Join(parts, " OR ") + ")"
	}
	paths := f.jsonpaths(true)
	if o.kind == opEq {
		// The value itself, and an array's elements.
		paths = append(f.jsonpaths(false), paths...)
	}
	from, j := g.values(content, paths)
	return "EXISTS (SELECT FROM " + from + " WHERE " + g.test(o, j) + ")"
}

// test is the condition o of a value j (jsonb, as SQL).
func (g *gen) test(o op, j string) string {
	switch o.kind {
	case opEq:
		return fmt.Sprintf("%s = %s::text::jsonb", j, g.args.Add(o.value))
	case opContains:
		return fmt.Sprintf("jsonb_typeof(%s) = 'string' AND strpos(%s, %s) > 0", j, fold("("+j+" #>> '{}')"), fold(g.args.Add(o.value)+"::text"))
	case opElemMatch:
		return g.document(o.elem, document{content: j})
	}
	parts := make([]string, len(o.bounds))
	for i, b := range o.bounds {
		parts[i] = fmt.Sprintf("%s %s %s", typed(o.typ, j), b.cmp, operand(o.typ, g.args.Add(b.value)))
	}
	return strings.Join(parts, " AND ")
}

// values are the values the jsonpaths read from content: a FROM item, and
// its value as SQL.
func (g *gen) values(content string, paths []string) (string, string) {
	branches := make([]string, len(paths))
	for i, p := range paths {
		branches[i] = fmt.Sprintf("SELECT j FROM jsonb_path_query(%s, %s::text::jsonpath) AS q(j)", content, g.args.Add(p))
	}
	v := g.alias()
	return "(" + strings.Join(branches, " UNION ALL ") + ") AS " + v + "(j)", v + ".j"
}

// fold is the text x with its width and case folded: NFKC, then Unicode
// case folding, which the collation pg_unicode_fast does whatever the
// database's collation.
func fold(x string) string {
	return "casefold(normalize(" + x + ", NFKC) COLLATE pg_unicode_fast)"
}

// sqlTypes are the SQL types of the value types; a string compares by code
// point (COLLATE "C").
var sqlTypes = map[valueType]string{typeNumber: "numeric", typeDate: "date", typeDateTime: "timestamptz"}

// typed is the value j (jsonb, as SQL) as typ, or NULL when it does not
// read as typ: a string; a number; a string of a date or a date-time, of
// the shape operandOf takes, that PostgreSQL reads.
func typed(typ valueType, j string) string {
	text := "(" + j + " #>> '{}')"
	switch typ {
	case typeString:
		return fmt.Sprintf(`(CASE WHEN jsonb_typeof(%s) = 'string' THEN %s END) COLLATE "C"`, j, text)
	case typeNumber:
		return fmt.Sprintf("CASE WHEN jsonb_typeof(%s) = 'number' THEN (%s)::numeric END", j, text)
	}
	shape := map[valueType]string{typeDate: dateShape.String(), typeDateTime: dateTimeShape.String()}[typ]
	return fmt.Sprintf("CASE WHEN jsonb_typeof(%s) = 'string' AND %s ~ '%s' AND pg_input_is_valid(%s, '%s') THEN (%s)::%s END",
		j, text, shape, text, sqlTypes[typ], text, sqlTypes[typ])
}

// operand is the argument arg (text) as typ.
func operand(typ valueType, arg string) string {
	if typ == typeString {
		return "(" + arg + `::text COLLATE "C")`
	}
	return "(" + arg + "::text)::" + sqlTypes[typ]
}

// Keys are the sort values of the record rec (its id, as SQL), one per
// key, each a scalar subquery.
func (s *Search) Keys(t Target, rec string, a *Args) []string {
	g := &gen{args: a, target: t, prefix: "k"}
	keys := make([]string, len(s.keys))
	for i, k := range s.keys {
		l, d, x := g.alias(), g.alias(), g.alias()
		from, j := g.values(d+".content", k.field.jsonpaths(true))
		order := "ASC"
		if k.desc {
			order = "DESC"
		}
		keys[i] = fmt.Sprintf("(SELECT %s.x FROM %s AS %s JOIN documents AS %s ON %s.id = %s.document_id CROSS JOIN LATERAL %s "+
			"CROSS JOIN LATERAL (SELECT %s AS x) AS %s WHERE %s.%s = %s AND %s.x IS NOT NULL ORDER BY %s.id DESC, %s.x %s LIMIT 1)",
			x, t.Link, l, d, d, l, from, typed(k.typ, j), x, l, t.Column, rec, x, d, x, order)
	}
	return keys
}

// Order is the order of the records, whose sort values are cols and whose
// id is id: each key, a record without a value last, then the id.
func (s *Search) Order(cols []string, id string) string {
	var parts []string
	for i, k := range s.keys {
		order := " ASC NULLS LAST"
		if k.desc {
			order = " DESC NULLS LAST"
		}
		parts = append(parts, cols[i]+order)
	}
	return strings.Join(append(parts, id+" ASC"), ", ")
}

// After is the condition a record (its sort values cols and its id id)
// meets when it comes after the anchor (its values anchors and its id
// anchorID) in Order.
func (s *Search) After(cols, anchors []string, id, anchorID string) string {
	var or []string
	for i := 0; i <= len(s.keys); i++ {
		var and []string
		for j := range i {
			and = append(and, cols[j]+" IS NOT DISTINCT FROM "+anchors[j])
		}
		if i == len(s.keys) {
			and = append(and, id+" > "+anchorID)
		} else {
			cmp := ">"
			if s.keys[i].desc {
				cmp = "<"
			}
			and = append(and, fmt.Sprintf("%s IS NOT NULL AND (%s IS NULL OR %s %s %s)", anchors[i], cols[i], cols[i], cmp, anchors[i]))
		}
		or = append(or, "("+strings.Join(and, " AND ")+")")
	}
	return "(" + strings.Join(or, " OR ") + ")"
}

// Sorted says whether the search has sort keys.
func (s *Search) Sorted() bool {
	return len(s.keys) > 0
}
