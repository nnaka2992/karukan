package changes

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/rules"
	"github.com/nnaka2992/karukan/internal/store"
)

// Answer is an accepted call's answer: the ids of the documents it made,
// by ref, and of the records each op made.
type Answer struct {
	Documents map[string]pgtype.UUID `json:"documents,omitempty"`
	Results   []Result               `json:"results"`
}

// Result is the records op Op made: a create_task's task and its first
// status row, a transition's or a move_version's status row, an
// open_wait's wait, a close_wait's wait_close, a dependency change's row.
// attach_documents makes none.
type Result struct {
	Op               int          `json:"op"`
	Task             *pgtype.UUID `json:"task,omitempty"`
	Status           *pgtype.UUID `json:"status,omitempty"`
	Wait             *pgtype.UUID `json:"wait,omitempty"`
	WaitClose        *pgtype.UUID `json:"wait_close,omitempty"`
	DependencyChange *pgtype.UUID `json:"dependency_change,omitempty"`
}

// rows are the rows a call writes, a list per column.
type rows struct {
	docIDs, docSchemas                            []pgtype.UUID
	docContents                                   [][]byte
	taskIDs, taskWorkflows                        []pgtype.UUID
	childIDs, parentIDs                           []pgtype.UUID
	statusTasks, statusIDs, statusPrevs           []pgtype.UUID
	statusWorkflows, statusVersions, statusStates []pgtype.UUID
	waitTasks, waitIDs, closeWaits, closeIDs      []pgtype.UUID
	changeTasks, changeOns, changeIDs             []pgtype.UUID
	changes                                       []string
	linkKinds                                     []string
	linkRecords, linkDocs                         []pgtype.UUID
	links                                         map[[3]string]bool
}

// plan is a call's rows being made: the ids to give, in order, and what
// was made.
type plan struct {
	w   *work
	ids []pgtype.UUID
	rows
	answer Answer
	// created are the tasks the call creates, by ref; last is each task's
	// latest status row.
	created map[string]pgtype.UUID
	last    map[rules.TaskKey]pgtype.UUID
	docs    map[string]pgtype.UUID
}

// next is the next id.
func (p *plan) next() pgtype.UUID {
	id := p.ids[0]
	p.ids = p.ids[1:]
	return id
}

// records is how many ids a call's rows take: one per document and per
// record an op makes.
func (c *Changes) records() int {
	n := len(c.docs)
	for _, o := range c.ops {
		switch o.kind {
		case createTask:
			n += 2
		case attachDocuments:
		default:
			n++
		}
	}
	return n
}

// write writes the call's rows and answers 200 with their ids. The ids
// are made first, in the order of the documents and then of the ops' rows:
// a status row's id is larger than the row before it.
func (s *Service) write(ctx context.Context, tx pgx.Tx, w *work, res rules.Result) (int, any, error) {
	ids, err := s.ids(ctx, tx, w.c.records())
	if err != nil {
		return 0, nil, err
	}
	p := &plan{w: w, ids: ids, created: map[string]pgtype.UUID{}, last: map[rules.TaskKey]pgtype.UUID{}, docs: map[string]pgtype.UUID{}}
	p.links = map[[3]string]bool{}
	for id, status := range w.status {
		p.last[rules.TaskKey{ID: id}] = status
	}
	p.documents()
	statuses := map[int]rules.Status{}
	for _, st := range res.Statuses {
		statuses[st.Op] = st
	}
	for i, o := range w.c.ops {
		p.op(i, o, statuses[i])
	}
	// Without documents the map is empty, and omitempty leaves it out.
	p.answer.Documents = p.docs
	return http.StatusOK, p.answer, p.insert(ctx, tx, uuid(w.c.project))
}

// documents makes the call's documents' rows.
func (p *plan) documents() {
	for _, d := range p.w.c.docs {
		id := p.next()
		p.docs[d.Ref] = id
		p.docIDs, p.docSchemas, p.docContents = append(p.docIDs, id), append(p.docSchemas, d.Schema), append(p.docContents, d.Content)
	}
}

// op makes op i's rows; st is its status row, if it writes one.
func (p *plan) op(i int, o op, st rules.Status) {
	r := Result{Op: i}
	switch o.kind {
	case createTask:
		task := p.next()
		p.created[o.ref] = task
		p.taskIDs, p.taskWorkflows = append(p.taskIDs, task), append(p.taskWorkflows, uuid(p.w.workflows[o.version]))
		if o.parent != (rules.TaskKey{}) {
			p.childIDs, p.parentIDs = append(p.childIDs, task), append(p.parentIDs, p.task(o.parent))
		}
		r.Task, r.Status = &task, p.status(st)
		p.link(o, map[string]pgtype.UUID{"task": task, "status": *r.Status})
	case transition, moveVersion:
		r.Status = p.status(st)
		p.link(o, map[string]pgtype.UUID{"status": *r.Status})
	case openWait:
		r.Wait = p.wait(o)
	case closeWait:
		r.WaitClose = p.close(o)
	case addDependency, removeDependency:
		r.DependencyChange = p.change(o)
	default:
		p.link(o, map[string]pgtype.UUID{o.target: p.record(i, o)})
	}
	p.answer.Results = append(p.answer.Results, r)
}

// task is k's id: its own, or the one the call gave it.
func (p *plan) task(k rules.TaskKey) pgtype.UUID {
	if k.Ref != "" {
		return p.created[k.Ref]
	}
	return uuid(k.ID)
}

// status makes the status row st; its prev_id is the task's latest row,
// none for a task's first.
func (p *plan) status(st rules.Status) *pgtype.UUID {
	id, task := p.next(), p.task(st.Task)
	p.statusTasks, p.statusIDs, p.statusPrevs = append(p.statusTasks, task), append(p.statusIDs, id), append(p.statusPrevs, p.last[st.Task])
	p.statusWorkflows = append(p.statusWorkflows, uuid(p.w.workflows[st.Version]))
	p.statusVersions, p.statusStates = append(p.statusVersions, uuid(st.Version)), append(p.statusStates, uuid(st.State))
	p.last[st.Task] = id
	return &id
}

func (p *plan) wait(o op) *pgtype.UUID {
	id := p.next()
	p.waitTasks, p.waitIDs = append(p.waitTasks, p.task(o.task)), append(p.waitIDs, id)
	p.link(o, map[string]pgtype.UUID{"wait": id})
	return &id
}

// close makes a wait's close; its documents attach to it by the wait.
func (p *plan) close(o op) *pgtype.UUID {
	id := p.next()
	p.closeWaits, p.closeIDs = append(p.closeWaits, uuid(o.wait)), append(p.closeIDs, id)
	p.link(o, map[string]pgtype.UUID{"wait_close": uuid(o.wait)})
	return &id
}

func (p *plan) change(o op) *pgtype.UUID {
	id, change := p.next(), "add"
	if o.kind == removeDependency {
		change = "remove"
	}
	p.changeTasks, p.changeOns, p.changeIDs = append(p.changeTasks, p.task(o.task)), append(p.changeOns, p.task(o.dependsOn)), append(p.changeIDs, id)
	p.changes = append(p.changes, change)
	p.link(o, map[string]pgtype.UUID{"dependency_change": id})
	return &id
}

// record is the id of op i's target, which attach_documents attaches to:
// a wait's close by its wait.
func (p *plan) record(i int, o op) pgtype.UUID {
	switch o.target {
	case "task":
		return p.task(o.task)
	case "wait_close":
		return p.w.closes[i]
	}
	return uuid(o.record)
}

// link attaches o's documents to the records by kind, each document to the
// record of its schema's target; a link made before is not made again.
func (p *plan) link(o op, records map[string]pgtype.UUID) {
	for _, d := range o.docs {
		kind := p.w.c.targets[d]
		record := records[kind]
		key := [3]string{kind, record.String(), d}
		if p.links[key] {
			continue
		}
		p.links[key] = true
		p.linkKinds, p.linkRecords, p.linkDocs = append(p.linkKinds, kind), append(p.linkRecords, record), append(p.linkDocs, p.docs[d])
	}
}

// insert writes the rows, a statement per table that has some.
func (p *plan) insert(ctx context.Context, tx pgx.Tx, project pgtype.UUID) error {
	steps := []struct {
		n     int
		write func() error
	}{
		{len(p.docIDs), func() error {
			return queries.InsertDocuments(ctx, tx, store.InsertDocumentsParams{Ids: p.docIDs, SchemaIds: p.docSchemas, Contents: p.docContents})
		}},
		{len(p.taskIDs), func() error {
			return queries.InsertTasks(ctx, tx, store.InsertTasksParams{Ids: p.taskIDs, ProjectID: project, WorkflowIds: p.taskWorkflows})
		}},
		{len(p.childIDs), func() error {
			return queries.InsertTaskParents(ctx, tx, store.InsertTaskParentsParams{ProjectID: project, TaskIds: p.childIDs, ParentIds: p.parentIDs})
		}},
		{len(p.statusIDs), func() error {
			return queries.InsertStatuses(ctx, tx, store.InsertStatusesParams{TaskIds: p.statusTasks, Ids: p.statusIDs, PrevIds: p.statusPrevs,
				WorkflowIds: p.statusWorkflows, VersionIds: p.statusVersions, StateIds: p.statusStates})
		}},
		{len(p.waitIDs), func() error {
			return queries.InsertWaits(ctx, tx, store.InsertWaitsParams{TaskIds: p.waitTasks, Ids: p.waitIDs})
		}},
		{len(p.closeIDs), func() error {
			return queries.InsertWaitCloses(ctx, tx, store.InsertWaitClosesParams{WaitIds: p.closeWaits, Ids: p.closeIDs})
		}},
		{len(p.changeIDs), func() error {
			return queries.InsertDependencyChanges(ctx, tx, store.InsertDependencyChangesParams{ProjectID: project, TaskIds: p.changeTasks,
				DependsOn: p.changeOns, Ids: p.changeIDs, Changes: p.changes})
		}},
		{len(p.linkDocs), func() error {
			return queries.InsertLinks(ctx, tx, store.InsertLinksParams{Kinds: p.linkKinds, Records: p.linkRecords, Documents: p.linkDocs})
		}},
	}
	for _, step := range steps {
		if step.n == 0 {
			continue
		}
		if err := step.write(); err != nil {
			return err
		}
	}
	return nil
}
