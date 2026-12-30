package changes

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

// LockArchive is the locks of an archive or an unarchive of a project
// (call.Call's Lock). The project's comes first, exclusive: every change
// of the project holds it, so none runs at once. Then comes the WIP lock,
// as the change takes the project's tasks out of the global count or back
// into it. The changes take them in this order too (takeLocks, then
// lockThenCount), and a project's WIP limit takes the WIP lock alone, so no
// two calls wait for each other in a cycle.
func (s *Service) LockArchive(project rules.ID) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := queries.LockExclusive(ctx, tx, s.projectKey(project)); err != nil {
			return err
		}
		return queries.LockWIP(ctx, tx)
	}
}

// Archive archives a project, or unarchives it, under LockArchive's locks,
// and returns the row's id. It refuses a project that is not there (404),
// and a change that repeats the current one (409). It checks no WIP limit:
// an unarchive may bring a count above its limit, as a lowered limit may.
func Archive(ctx context.Context, tx pgx.Tx, project rules.ID, archive bool) (pgtype.UUID, error) {
	archived, err := archived(ctx, tx, project)
	if err == nil && archived == archive {
		err = problem.ArchiveUnchanged(idText(project), archived)
	}
	if err != nil {
		return pgtype.UUID{}, err
	}
	return queries.InsertArchiveChange(ctx, tx, store.InsertArchiveChangeParams{ProjectID: uuid(project), Archive: archive})
}

// CheckOpen refuses a write to a project that is not there (404) or is
// archived (409). The call holds a lock that an archive takes too.
func CheckOpen(ctx context.Context, tx pgx.Tx, project rules.ID) error {
	archived, err := archived(ctx, tx, project)
	if err == nil && archived {
		err = problem.Archived(idText(project))
	}
	return err
}

// archived is whether a project is archived: a 404 when it is not there.
func archived(ctx context.Context, tx pgx.Tx, project rules.ID) (bool, error) {
	archived, err := queries.ProjectArchived(ctx, tx, uuid(project))
	if errors.Is(err, pgx.ErrNoRows) {
		err = problem.NotFound("PROJECT_NOT_FOUND", "project %s is not there", idText(project))
	}
	return archived, err
}
