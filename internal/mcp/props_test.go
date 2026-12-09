package mcp

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// stateID draws a state id: a few, so that draws meet. Each call is a new
// generator: the tests run in parallel, and rapid v1.3.0 races when two
// goroutines draw from one generator.
func stateID() *rapid.Generator[string] {
	return rapid.SampledFrom([]string{"s0", "s1", "s2", "s3", "s4", "s5"})
}

// statesOf draws a version's states: distinct ids, each with a name.
func statesOf(t *rapid.T) []state {
	ids := rapid.SliceOfDistinct(stateID(), rapid.ID[string]).Draw(t, "ids")
	states := make([]state, len(ids))
	for i, id := range ids {
		states[i] = state{id, rapid.String().Draw(t, "name")}
	}
	return states
}

// nameIn is the state id among states, or the state with no name.
func nameIn(states []state, id string) state {
	if k := slices.IndexFunc(states, func(s state) bool { return s.ID == id }); k >= 0 {
		return states[k]
	}
	return state{ID: id}
}

// A state is named as its version names it, and a state the version does
// not have has no name.
func TestAStateHasItsVersionsName(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		states := statesOf(t)
		ids := rapid.SliceOf(stateID()).Draw(t, "asked")
		got := namesOf(states).states(ids)
		want := make([]state, len(ids))
		for i, id := range ids {
			want[i] = nameIn(states, id)
		}
		// An empty list too is a list, not null.
		if got == nil || !slices.Equal(got, want) {
			t.Fatalf("states(%v) = %v, want %v, in %v", ids, got, want, states)
		}
	})
}

// drawVersion draws a version as the API gives it, whose states name some
// of the ids its other fields hold.
func drawVersion(t *rapid.T) apiVersion {
	v := apiVersion{
		ID: "v", Workflow: "w", InitialState: stateID().Draw(t, "initial"), States: statesOf(t),
		BlockedStates: rapid.SliceOf(stateID()).Draw(t, "blocked"), FinishedStates: rapid.SliceOf(stateID()).Draw(t, "finished"),
		WIPStates: rapid.SliceOf(stateID()).Draw(t, "wip"), SiblingOnlyDependencies: rapid.Bool().Draw(t, "sibling"),
		Documents: rapid.SliceOf(rapid.String()).Draw(t, "documents"),
	}
	if rapid.Bool().Draw(t, "limited") {
		depth := rapid.Int64().Draw(t, "depth")
		v.MaxDepth = &depth
	}
	for range rapid.IntRange(0, 4).Draw(t, "transitions") {
		v.Transitions = append(v.Transitions, [2]string{stateID().Draw(t, "from"), stateID().Draw(t, "to")})
	}
	for range rapid.IntRange(0, 4).Draw(t, "conditions") {
		v.Conditions = append(v.Conditions, apiCondition{stateID().Draw(t, "state"), rapid.SampledFrom([]string{"child", "dependency"}).Draw(t, "relation")})
	}
	return v
}

// idsOf are the ids of the states v names but in its states, in one order:
// its initial state, its transitions', its conditions', its blocked,
// finished and WIP states.
func idsOf(v apiVersion) []string {
	ids := []string{v.InitialState}
	for _, t := range v.Transitions {
		ids = append(ids, t[0], t[1])
	}
	for _, c := range v.Conditions {
		ids = append(ids, c.State)
	}
	return slices.Concat(ids, v.BlockedStates, v.FinishedStates, v.WIPStates)
}

// refsOf are the states v names but in its states, in idsOf's order.
func refsOf(v version) []state {
	refs := []state{v.InitialState}
	for _, t := range v.Transitions {
		refs = append(refs, t[0], t[1])
	}
	for _, c := range v.Conditions {
		refs = append(refs, c.State)
	}
	return slices.Concat(refs, v.BlockedStates, v.FinishedStates, v.WIPStates)
}

// A version keeps everything the API gave, with each state named as its
// states name it.
func TestAVersionNamesEveryState(t *testing.T) {
	t.Parallel()
	rapid.Check(t, checkNamed)
}

func checkNamed(t *rapid.T) {
	v := drawVersion(t)
	got := v.named()
	want := make([]state, 0)
	for _, id := range idsOf(v) {
		want = append(want, nameIn(v.States, id))
	}
	same := slices.Equal(refsOf(got), want) && len(got.Transitions) == len(v.Transitions) && len(got.Conditions) == len(v.Conditions) &&
		got.ID == v.ID && got.Workflow == v.Workflow && slices.Equal(got.States, v.States) && got.MaxDepth == v.MaxDepth &&
		got.SiblingOnlyDependencies == v.SiblingOnlyDependencies && slices.Equal(got.Documents, v.Documents)
	for i, c := range v.Conditions {
		same = same && got.Conditions[i].Relation == c.Relation
	}
	if !same {
		t.Fatalf("%+v is %+v", v, got)
	}
}

// An id is one path segment, whatever it holds: it reads back as itself,
// and has no slash, dot, question mark or hash to make the path another.
// An id that is a UUID is as it is.
func TestAnIDIsOneSegment(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.OneOf(rapid.String(), rapid.SampledFrom([]string{".", "..", "a/b", "../x", "?x", "#", "%2F"})).Draw(t, "s")
		got := segment(s)
		if back, err := url.PathUnescape(got); err != nil || back != s || strings.ContainsAny(got, "/.?#") {
			t.Fatalf("segment(%q) = %q, which reads %q (%v)", s, got, back, err)
		}
	})
	if id := "0193a8b2-7c4d-7e5f-8a6b-1c2d3e4f5a6b"; segment(id) != id {
		t.Fatalf("segment(%q) = %q", id, segment(id))
	}
}

// A path is its segments, each escaped.
func TestAPathIsItsSegments(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		segments := rapid.SliceOf(rapid.String()).Draw(t, "segments")
		escaped := make([]string, len(segments))
		for i, s := range segments {
			escaped[i] = segment(s)
		}
		if got := apiPath(segments...); got != strings.Repeat("/", min(len(segments), 1))+strings.Join(escaped, "/") {
			t.Fatalf("apiPath(%q) = %q", segments, got)
		}
	})
}

// A problem's text is its code and detail, or its title and detail when it
// has no code.
func TestAProblemsTextIsItsCodeAndDetail(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		code, title, detail := rapid.String().Draw(t, "code"), rapid.String().Draw(t, "title"), rapid.String().Draw(t, "detail")
		want := code + ": " + detail
		if code == "" {
			want = title + ": " + detail
		}
		if got := (&problemError{Title: title, Detail: detail, Code: code}).Error(); got != want {
			t.Fatalf("%q %q %q is %q", code, title, detail, got)
		}
	})
}

// A page's query has page_size and page_token when they are given, and
// nothing else.
func TestAPagesQuery(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		var size *int
		want := url.Values{}
		if rapid.Bool().Draw(t, "sized") {
			n := rapid.Int().Draw(t, "size")
			size = &n
			want.Set("page_size", strconv.Itoa(n))
		}
		token := rapid.String().Draw(t, "token")
		if token != "" {
			want.Set("page_token", token)
		}
		if got := pageQuery(size, token); got.Encode() != want.Encode() {
			t.Fatalf("pageQuery(%v, %q) = %v", size, token, got)
		}
	})
}

// drawViolation draws the violation of operation op as the API may write
// it, with space around its tokens, and as compact JSON.
func drawViolation(t *rapid.T, op int) (json.RawMessage, string) {
	rule := rapid.SampledFrom([]string{"W2", "CYCLE", "WIP_PROJECT", "R3"}).Draw(t, "rule")
	task := string(mustMarshal(rapid.StringMatching(`[ -~]{0,8}`).Draw(t, "task")))
	space := rapid.SampledFrom([]string{"", " ", "\n", "\t "}).Draw(t, "space")
	raw := "{" + space + `"rule"` + space + ":" + space + `"` + rule + `",` + space + `"op":` + strconv.Itoa(op) + `,"task"` + space + ":" + task + space + "}"
	return json.RawMessage(raw), `{"rule":"` + rule + `","op":` + strconv.Itoa(op) + `,"task":` + task + "}"
}

func checkViolationsText(t *rapid.T) {
	detail := rapid.StringMatching(`[ -~]{0,40}`).Draw(t, "detail")
	n := rapid.OneOf(rapid.IntRange(1, 45), rapid.IntRange(maxViolations-1, maxViolations+2)).Draw(t, "n")
	violations := make([]json.RawMessage, n)
	want := []string{detail}
	for i := range violations {
		var line string
		violations[i], line = drawViolation(t, i)
		want = append(want, line)
	}
	if rest := n - maxViolations; rest > 0 {
		more := " more violations"
		if rest == 1 {
			more = " more violation"
		}
		want = append(want[:maxViolations+1], "... and "+strconv.Itoa(rest)+more)
	}
	got := violationsText(detail, violations)
	if !slices.Equal(strings.Split(got, "\n"), want) {
		t.Fatalf("%d violations: %q, want %q", n, got, want)
	}
	// A problem with violations has that text.
	if p := (&problemError{Title: "T", Detail: detail, Violations: violations}); p.Error() != got {
		t.Fatalf("%q", p.Error())
	}
}

// A rule violation's text is its detail, then each violation as compact
// JSON, one a line, to maxViolations of them; past it, a last line says how
// many more there are.
func TestTheTextOfViolations(t *testing.T) {
	t.Parallel()
	rapid.Check(t, checkViolationsText)
	for n, last := range map[int]string{20: `{"rule":"W2","op":19}`, 21: "... and 1 more violation", 22: "... and 2 more violations"} {
		violations := slices.Repeat([]json.RawMessage{json.RawMessage(`{"rule": "W2", "op": 19}`)}, n)
		if lines := strings.Split(violationsText("d", violations), "\n"); len(lines) != min(n, 21)+1 || lines[len(lines)-1] != last {
			t.Fatalf("%d: %q", n, lines)
		}
	}
}
