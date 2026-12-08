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
	w := &recorder{header: http.Header{}, status: http.StatusOK}
	c.api.ServeHTTP(w, r)
	if w.header.Get("Content-Type") == "application/problem+json" {
		var p problemError
		_ = json.Unmarshal(w.body.Bytes(), &p) // the API's own problem: never fails
		return &p
	}
	if w.status != http.StatusOK {
		return fmt.Errorf("karukan answered GET %s with %d %s", target, w.status, http.StatusText(w.status))
	}
	return json.Unmarshal(w.body.Bytes(), out)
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
// without a code (a 500 or a 503): both are ASCII English.
type problemError struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
}

func (p *problemError) Error() string {
	return problemText(p.Code, p.Title, p.Detail)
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
