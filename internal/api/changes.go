package api

import (
	"context"
	"net/http"

	"github.com/nnaka2992/karukan/internal/changes"
	"github.com/nnaka2992/karukan/internal/request"
)

// changeProject applies operations to a project in one call
// (internal/changes): its request is read, its documents checked against
// their schemas and the versions it names read before the transaction.
func (s *Server) changeProject(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		project, err := request.ID("project", r.PathValue("project"))
		if err != nil {
			return write{}, err
		}
		var req changes.Request
		content, err := request.Decode(raw, &req)
		if err != nil {
			return write{}, err
		}
		c, err := changes.Read(project.Bytes, req, s.changes.MaxOperations)
		if err != nil {
			return write{}, err
		}
		docs := c.Documents()
		err = s.checkAll(ctx, docs)
		if err == nil {
			err = c.Route(docs)
		}
		if err == nil {
			err = s.changes.Versions(ctx, s.db, c)
		}
		return write{name: "POST /projects/" + project.String() + "/changes", content: content,
			lock: s.changes.Lock(c), body: s.changes.Body(c)}, err
	})
}
