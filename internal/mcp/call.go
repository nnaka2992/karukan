package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// caller sends a tool's requests to the API, in process.
type caller struct{ api http.Handler }

// get reads path, with query, from the API into out, which is the 200's
// JSON. A problem is an error (problemError), and so is any other answer:
// an empty id can leave a path that the API's router cleans into another
// route's, and redirects.
func (c caller) get(ctx context.Context, path string, query url.Values, out any) error {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) // escaped segments and an encoded query: never fails
	answer, err := c.send(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(answer, out)
}

// post sends the API body, a JSON object, to path, with key as its
// Idempotency-Key, and returns the answer of its success (2xx) as the API
// wrote it.
func (c caller) post(ctx context.Context, path, key string, body []byte) (json.RawMessage, error) {
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body)) // an escaped path: never fails
	r.Header.Set("Idempotency-Key", key)
	r.Header.Set("Content-Type", "application/json")
	answer, err := c.send(r)
	if err == nil && !json.Valid(answer) {
		err = fmt.Errorf("karukan answered POST %s with %q, which is not JSON", path, answer)
	}
	return answer, err
}

// send sends the API r and returns the body of its success (2xx). A problem
// is an error (problemError), and so is any other answer.
func (c caller) send(r *http.Request) ([]byte, error) {
	w := &recorder{header: http.Header{}, status: http.StatusOK}
	c.api.ServeHTTP(w, r)
	if w.header.Get("Content-Type") == "application/problem+json" {
		var p problemError
		_ = json.Unmarshal(w.body.Bytes(), &p) // the API's own problem: never fails
		return nil, &p
	}
	if w.status/100 != 2 {
		return nil, fmt.Errorf("karukan answered %s %s with %d %s", r.Method, r.URL.RequestURI(), w.status, http.StatusText(w.status))
	}
	return w.body.Bytes(), nil
}

// recorder is what the API answers a call: its status (200 until the
// handler writes another), its header and its body.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(status int)      { r.status = status }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }

// problemError is a problem the API answered: the tool's error. Its text
// is the problem's code and detail, or its title and detail for a problem
// without a code (a 500, a 503, a reused key): all are ASCII English. A
// rule violation's text is its detail and its violations
// (violationsText).
type problemError struct {
	Title      string            `json:"title"`
	Detail     string            `json:"detail"`
	Code       string            `json:"code"`
	Violations []json.RawMessage `json:"violations"`
}

func (p *problemError) Error() string {
	if len(p.Violations) > 0 {
		return violationsText(p.Detail, p.Violations)
	}
	return problemText(p.Code, p.Title, p.Detail)
}

// maxViolations is the most violations an error lists, one a line: a
// client may cut the middle out of a long error (Claude Code keeps the
// first and the last 5,000 characters of one over about 11,000), and a
// violation takes up to about 200.
const maxViolations = 20

// violationsText is the text of a rule violation: its detail, then each
// violation as compact JSON, with its rule and the index of its operation,
// one a line; past maxViolations, how many more there are.
func violationsText(detail string, violations []json.RawMessage) string {
	var b bytes.Buffer
	b.WriteString(detail)
	for i, v := range violations {
		if i == maxViolations {
			rest := len(violations) - i
			fmt.Fprintf(&b, "\n... and %d more %s", rest, plural(rest, "violation"))
			break
		}
		b.WriteByte('\n')
		_ = json.Compact(&b, v) // a value of the API's JSON: never fails
	}
	return b.String()
}

// plural is noun, for n of it.
func plural(n int, noun string) string {
	if n == 1 {
		return noun
	}
	return noun + "s"
}

// problemText is the text of a problem: "CODE: detail", or "Title: detail"
// without a code.
func problemText(code, title, detail string) string {
	if code == "" {
		code = title
	}
	return code + ": " + detail
}

// isProblem says whether err is a problem with code.
func isProblem(err error, code string) bool {
	p, ok := errors.AsType[*problemError](err)
	return ok && p.Code == code
}

// apiPath is the API's path of segments, each escaped as one segment: an id
// with a slash or a dot cannot name another route, and the API refuses it
// as an id (BAD_ID).
func apiPath(segments ...string) string {
	var b strings.Builder
	for _, s := range segments {
		b.WriteString("/" + segment(s))
	}
	return b.String()
}

// segment is s escaped as one path segment. url.PathEscape leaves dots,
// with which "." and ".." would be cleaned out of the path.
func segment(s string) string {
	return strings.ReplaceAll(url.PathEscape(s), ".", "%2E")
}

// pageQuery is a list's query: page_size and page_token, when given.
func pageQuery(size *int, token string) url.Values {
	q := url.Values{}
	if size != nil {
		q.Set("page_size", strconv.Itoa(*size))
	}
	if token != "" {
		q.Set("page_token", token)
	}
	return q
}
