package api

import (
	"context"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/nnaka2992/karukan/internal/changes"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/store"
)

// The WIP limits. A call that sets one takes the WIP lock (one for all of
// karukan, exclusive) before its key is looked up, and adds one row, whose
// id the database makes after the lock: the row with the largest id is the
// limit now. A limit is never refused for the count it is below; 0 stops
// new WIP; no call removes a limit. An archived project takes none (409): an
// archive takes the WIP lock too, so none commits while a limit is set.

type wipLimitRequest struct {
	MaxWIP *int64 `json:"max_wip"`
}

// setProjectWIPLimit sets a project's WIP limit.
func (s *Server) setProjectWIPLimit(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		project, err := request.ID("project", r.PathValue("project"))
		if err != nil {
			return write{}, err
		}
		limit, content, err := maxWIP(raw)
		return write{name: "POST /projects/" + project.String() + "/wip-limits", content: content, lock: lockWIP,
			body: func(ctx context.Context, tx pgx.Tx) (int, any, error) {
				if err := changes.CheckOpen(ctx, tx, project.Bytes); err != nil {
					return 0, nil, err
				}
				made, err := queries.InsertProjectWIPLimit(ctx, tx, store.InsertProjectWIPLimitParams{ProjectID: project, MaxWip: limit})
				return http.StatusCreated, created{ID: made}, err
			}}, err
	})
}

// setGlobalWIPLimit sets the WIP limit of all of karukan.
func (s *Server) setGlobalWIPLimit(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, func(ctx context.Context, raw []byte) (write, error) {
		limit, content, err := maxWIP(raw)
		return write{name: "POST /wip-limits", content: content, lock: lockWIP,
			body: func(ctx context.Context, tx pgx.Tx) (int, any, error) {
				made, err := queries.InsertGlobalWIPLimit(ctx, tx, limit)
				return http.StatusCreated, created{ID: made}, err
			}}, err
	})
}

// maxWIP reads a limit's request: max_wip, 0 or more (BAD_MAX_WIP), and at
// most what the database's integer holds.
func maxWIP(raw []byte) (int32, []byte, error) {
	var req wipLimitRequest
	content, err := request.Decode(raw, &req)
	if err == nil && req.MaxWIP == nil {
		err = request.Missing("max_wip")
	}
	if err == nil && (*req.MaxWIP < 0 || *req.MaxWIP > math.MaxInt32) {
		err = problem.Invalid("BAD_MAX_WIP", "max_wip is %d; a WIP limit is 0 to %d", *req.MaxWIP, math.MaxInt32)
	}
	if err != nil {
		return 0, nil, err
	}
	return int32(*req.MaxWIP), content, nil
}

// lockWIP takes the WIP lock.
func lockWIP(ctx context.Context, tx pgx.Tx) error {
	return queries.LockWIP(ctx, tx)
}
