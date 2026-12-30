package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/changes"
	"github.com/nnaka2992/karukan/internal/request"
)

// archiveProject archives a project, or unarchives it (internal/changes).
// The request has no member.
func (s *Server) archiveProject(archive bool) http.HandlerFunc {
	name := "/unarchive"
	if archive {
		name = "/archive"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.serve(w, r, func(_ context.Context, raw []byte) (write, error) {
			project, err := request.ID("project", r.PathValue("project"))
			if err != nil {
				return write{}, err
			}
			content, err := request.Decode(raw, &struct{}{})
			return write{name: "POST /projects/" + project.String() + name, content: content, lock: s.changes.LockArchive(project.Bytes),
				body: func(ctx context.Context, tx pgx.Tx) (int, any, error) {
					made, err := changes.Archive(ctx, tx, project.Bytes, archive)
					return http.StatusCreated, created{ID: made}, err
				}}, err
		})
	}
}
