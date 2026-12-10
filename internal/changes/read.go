package changes

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/rules"
)

// Request is a project's changes as the client sends them.
type Request struct {
	Documents  []request.Document `json:"documents"`
	Operations []Operation        `json:"operations"`
}

// Operation is one operation as the request writes it. Which members it
// takes depends on op (members).
type Operation struct {
	Op        *string  `json:"op"`
	Ref       *string  `json:"ref"`
	Task      *string  `json:"task"`
	Parent    *string  `json:"parent"`
	Version   *string  `json:"version"`
	ToState   *string  `json:"to_state"`
	IfStatus  *string  `json:"if_status"`
	Wait      *string  `json:"wait"`
	DependsOn *string  `json:"depends_on"`
	Target    *Target  `json:"target"`
	Documents []string `json:"documents"`
}

// Target is the record attach_documents attaches documents to: its kind,
// and its own id, as a call's results give it. A task may also be named by
// the ref of an earlier create_task of the call.
type Target struct {
	Kind *string `json:"kind"`
	ID   *string `json:"id"`
}

// The ops.
const (
	createTask       = "create_task"
	transition       = "transition"
	moveVersion      = "move_version"
	openWait         = "open_wait"
	closeWait        = "close_wait"
	addDependency    = "add_dependency"
	removeDependency = "remove_dependency"
	attachDocuments  = "attach_documents"
)

// members are the members each op takes besides op.
var members = map[string][]string{
	createTask:       {"ref", "version", "parent", "documents"},
	transition:       {"task", "to_state", "if_status", "documents"},
	moveVersion:      {"task", "version", "to_state", "if_status", "documents"},
	openWait:         {"task", "documents"},
	closeWait:        {"task", "wait", "documents"},
	addDependency:    {"task", "depends_on", "documents"},
	removeDependency: {"task", "depends_on", "documents"},
	attachDocuments:  {"target", "documents"},
}

// kinds are the kinds of record a document on each op attaches to. A
// create_task's goes to the task or to its first status row, by its
// schema's target; an attach_documents' to its target.
var kinds = map[string][]string{
	createTask:       {"task", "status"},
	transition:       {"status"},
	moveVersion:      {"status"},
	openWait:         {"wait"},
	closeWait:        {"wait_close"},
	addDependency:    {"dependency_change"},
	removeDependency: {"dependency_change"},
}

// attachable are the kinds of record attach_documents attaches documents
// to: a project's records. Documents of a workflow or a version are the
// definition calls'.
var attachable = []string{"project", "task", "status", "wait", "wait_close", "dependency_change"}

// op is an operation whose shape was checked. Its tasks are named as
// internal/rules names them: an existing one by its id, one the call
// creates by its ref.
type op struct {
	kind string
	// task is the task the op is on; for attach_documents, the target when
	// it is a task.
	task rules.TaskKey
	// ref and parent are a create_task's.
	ref    string
	parent rules.TaskKey
	// version is a create_task's or a move_version's; toState a
	// transition's or a move_version's (zero: none).
	version, toState rules.ID
	// ifStatus is a transition's or a move_version's if_status: the status
	// row its task's latest must be (nil: none; the nil UUID is a row no
	// task has).
	ifStatus *rules.ID
	// wait is a close_wait's.
	wait rules.ID
	// dependsOn is a dependency change's.
	dependsOn rules.TaskKey
	// target and record are an attach_documents' target: its kind, and its
	// record's id (none for a task).
	target string
	record rules.ID
	// docs are the refs of the documents the op attaches.
	docs []string
}

// kinds are the kinds of record o's documents attach to.
func (o op) kinds() []string {
	if o.kind == attachDocuments {
		return []string{o.target}
	}
	return kinds[o.kind]
}

// rule is o as internal/rules applies it.
func (o op) rule() rules.Op {
	switch o.kind {
	case createTask:
		return rules.CreateTask{Ref: o.ref, Version: o.version, Parent: o.parent}
	case transition:
		return rules.Transition{Task: o.task, ToState: o.toState}
	case moveVersion:
		return rules.MoveVersion{Task: o.task, Version: o.version, ToState: o.toState}
	case openWait:
		return rules.OpenWait{Task: o.task}
	case closeWait:
		return rules.CloseWait{Task: o.task, Wait: o.wait}
	case addDependency:
		return rules.AddDependency{Task: o.task, DependsOn: o.dependsOn}
	case removeDependency:
		return rules.RemoveDependency{Task: o.task, DependsOn: o.dependsOn}
	}
	return rules.AttachDocuments{}
}

// Changes is a request whose shape was checked (Read), and what the
// service reads for it.
type Changes struct {
	project rules.ID
	ops     []op
	// docs are the documents the request makes, in its order; targets is
	// each one's schema's target, by ref (Route).
	docs    []request.Attached
	targets map[string]string
	// exclusive says an op adds or removes a dependency: the call takes
	// the project's lock exclusively, and no task's.
	exclusive bool
	// defs and workflows are the versions the ops name (Versions), and
	// their workflows.
	defs      rules.Definitions
	workflows map[rules.ID]rules.ID
}

// Documents are the documents the request makes, their shapes checked; the
// caller checks each against its schema and hands them to Route.
func (c *Changes) Documents() []request.Attached {
	return c.docs
}

// Route takes the request's documents with their schemas' targets: each
// must be one of the kinds of record each op that names it attaches to
// (DOCUMENT_TARGET_MISMATCH).
func (c *Changes) Route(docs []request.Attached) error {
	c.targets = map[string]string{}
	for _, d := range docs {
		c.targets[d.Ref] = d.Target
	}
	for i, o := range c.ops {
		for _, d := range o.docs {
			if !slices.Contains(o.kinds(), c.targets[d]) {
				return invalid(i, "DOCUMENT_TARGET_MISMATCH", "document %q has a schema for %s records; the op attaches it to a %s",
					d, c.targets[d], strings.Join(o.kinds(), " or "))
			}
		}
	}
	return nil
}

// Read checks a request's shape (400) and reads it. It has 1 to maxOps
// operations (NO_OPERATIONS, TOO_MANY_OPERATIONS). Each names its op
// (UNKNOWN_OPERATION) and has the members that op takes, and no other
// (MISSING_FIELD, BAD_OPERATION). An id is a UUID (BAD_ID). A task is named
// by its id or by the ref of an earlier create_task (UNKNOWN_REF); a
// create_task's ref is new and not a UUID (DUPLICATE_REF, BAD_REF). A task
// has at most one transition or move_version (MULTIPLE_STATE_OPS), and a
// (task, depends_on) pair at most one dependency change
// (MULTIPLE_DEPENDENCY_CHANGES). attach_documents attaches documents
// (NO_DOCUMENTS) to a record of the project (BAD_TARGET: never a workflow
// or a version, which the definition calls attach to). An op's documents
// are the request's (UNKNOWN_DOCUMENT_REF), each once (DUPLICATE_REF), and
// the request's documents are request.Documents'.
func Read(project rules.ID, req Request, maxOps int) (*Changes, error) {
	if len(req.Operations) == 0 {
		return nil, problem.Invalid("NO_OPERATIONS", "operations must hold at least one operation")
	}
	if len(req.Operations) > maxOps {
		return nil, problem.Invalid("TOO_MANY_OPERATIONS", "%d operations; a call has at most %d", len(req.Operations), maxOps)
	}
	r := &reader{refs: map[string]bool{}, stated: map[rules.TaskKey]bool{}, pairs: map[[2]rules.TaskKey]bool{},
		documents: map[string]bool{}, uses: map[string][]string{}}
	for _, d := range req.Documents {
		r.documents[d.Ref] = true
	}
	c := &Changes{project: project}
	for i, o := range req.Operations {
		read, err := r.op(i, o)
		if err != nil {
			return nil, err
		}
		c.ops = append(c.ops, read)
		c.exclusive = c.exclusive || read.kind == addDependency || read.kind == removeDependency
	}
	docs, err := request.Documents(req.Documents, r.uses)
	c.docs = docs
	return c, err
}

// reader reads a request's ops in order.
type reader struct {
	// refs are the refs of the create_tasks read so far.
	refs map[string]bool
	// stated are the tasks with a transition or move_version so far, and
	// pairs the (task, depends_on) pairs with a dependency change.
	stated map[rules.TaskKey]bool
	pairs  map[[2]rules.TaskKey]bool
	// documents are the request's documents' refs, and uses the kinds of
	// record each is attached to.
	documents map[string]bool
	uses      map[string][]string
}

// invalid is a 400 of op i.
func invalid(i int, code, format string, args ...any) *problem.Problem {
	p := problem.Invalid(code, "op %d: %s", i, fmt.Sprintf(format, args...))
	p.Op = &i
	return p
}

// op reads op i.
func (r *reader) op(i int, o Operation) (op, error) {
	if o.Op == nil {
		return op{}, invalid(i, "MISSING_FIELD", "op is required")
	}
	takes, known := members[*o.Op]
	if !known {
		return op{}, invalid(i, "UNKNOWN_OPERATION", "%q is not an operation", *o.Op)
	}
	for _, m := range present(o) {
		if !slices.Contains(takes, m) {
			return op{}, invalid(i, "BAD_OPERATION", "%s takes no %s", *o.Op, m)
		}
	}
	read, err := r.read(i, *o.Op, o)
	if err == nil {
		err = r.documentsOf(i, read)
	}
	return read, err
}

// present are the members o has besides op and documents, which every
// operation takes (members).
func present(o Operation) []string {
	var out []string
	for name, set := range map[string]bool{"ref": o.Ref != nil, "task": o.Task != nil, "parent": o.Parent != nil,
		"version": o.Version != nil, "to_state": o.ToState != nil, "if_status": o.IfStatus != nil, "wait": o.Wait != nil,
		"depends_on": o.DependsOn != nil, "target": o.Target != nil} {
		if set {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// read reads op i, of kind, by its kind.
func (r *reader) read(i int, kind string, o Operation) (op, error) {
	read := op{kind: kind, docs: o.Documents}
	var err error
	switch kind {
	case createTask:
		err = r.createTask(i, o, &read)
	case transition, moveVersion:
		err = r.stateOp(i, o, &read)
	case openWait:
		read.task, err = r.taskKey(i, "task", o.Task)
	case closeWait:
		read.task, err = r.taskKey(i, "task", o.Task)
		if err == nil {
			read.wait, err = idOf(i, "wait", o.Wait)
		}
	case addDependency, removeDependency:
		err = r.dependencyChange(i, o, &read)
	default:
		err = r.attach(i, o, &read)
	}
	return read, err
}

// taskKey reads the task field names: an id, or the ref of an earlier
// create_task.
func (r *reader) taskKey(i int, field string, s *string) (rules.TaskKey, error) {
	if s == nil {
		return rules.TaskKey{}, invalid(i, "MISSING_FIELD", "%s is required", field)
	}
	if u, ok := id.Parse(*s); ok {
		return rules.TaskKey{ID: u.Bytes}, nil
	}
	if !r.refs[*s] {
		return rules.TaskKey{}, invalid(i, "UNKNOWN_REF", "%s is %q, which no earlier create_task of the call creates", field, *s)
	}
	return rules.TaskKey{Ref: *s}, nil
}

// idOf reads a record's id: a UUID.
func idOf(i int, field string, s *string) (rules.ID, error) {
	if s == nil {
		return rules.ID{}, invalid(i, "MISSING_FIELD", "%s is required", field)
	}
	u, ok := id.Parse(*s)
	if !ok {
		return rules.ID{}, invalid(i, "BAD_ID", "%s is not a UUID: %q", field, *s)
	}
	return u.Bytes, nil
}

func (r *reader) createTask(i int, o Operation, read *op) error {
	if o.Ref == nil || *o.Ref == "" {
		return invalid(i, "MISSING_FIELD", "ref is required")
	}
	if _, ok := id.Parse(*o.Ref); ok {
		return invalid(i, "BAD_REF", "ref is %q, which reads as an id; a ref must not be a UUID", *o.Ref)
	}
	if r.refs[*o.Ref] {
		return invalid(i, "DUPLICATE_REF", "ref %q names a task an earlier create_task creates", *o.Ref)
	}
	var err error
	read.ref = *o.Ref
	read.version, err = idOf(i, "version", o.Version)
	if err == nil && o.Parent != nil {
		read.parent, err = r.taskKey(i, "parent", o.Parent)
	}
	r.refs[*o.Ref] = true
	return err
}

// stateOp reads a transition (to_state required) or a move_version.
func (r *reader) stateOp(i int, o Operation, read *op) error {
	var err error
	read.task, err = r.taskKey(i, "task", o.Task)
	if err == nil && read.kind == moveVersion {
		read.version, err = idOf(i, "version", o.Version)
	}
	if err == nil && (read.kind == transition || o.ToState != nil) {
		read.toState, err = idOf(i, "to_state", o.ToState)
	}
	if err == nil && o.IfStatus != nil {
		read.ifStatus, err = ifStatus(i, read.task, *o.IfStatus)
	}
	if err == nil && r.stated[read.task] {
		err = invalid(i, "MULTIPLE_STATE_OPS", "an earlier op changes the state of task %s; a call has one transition or move_version per task", keyText(read.task))
	}
	r.stated[read.task] = true
	return err
}

// ifStatus reads the if_status s of op i on task: the id of a status row of
// a task that is there, not one the call creates.
func ifStatus(i int, task rules.TaskKey, s string) (*rules.ID, error) {
	if task.Ref != "" {
		return nil, invalid(i, "IF_STATUS_OF_NEW_TASK", "if_status names a status row of a task that is there; %q is one the call creates", task.Ref)
	}
	row, err := idOf(i, "if_status", &s)
	return &row, err
}

func (r *reader) dependencyChange(i int, o Operation, read *op) error {
	var err error
	read.task, err = r.taskKey(i, "task", o.Task)
	if err == nil {
		read.dependsOn, err = r.taskKey(i, "depends_on", o.DependsOn)
	}
	pair := [2]rules.TaskKey{read.task, read.dependsOn}
	if err == nil && r.pairs[pair] {
		err = invalid(i, "MULTIPLE_DEPENDENCY_CHANGES", "an earlier op changes the dependency of %s on %s", keyText(read.task), keyText(read.dependsOn))
	}
	r.pairs[pair] = true
	return err
}

// attach reads an attach_documents: its target, a task by its id or ref,
// any other record by its id.
func (r *reader) attach(i int, o Operation, read *op) error {
	if o.Target == nil {
		return invalid(i, "MISSING_FIELD", "target is required")
	}
	if len(o.Documents) == 0 {
		return invalid(i, "NO_DOCUMENTS", "documents must hold at least one document")
	}
	tg := *o.Target
	if tg.Kind == nil {
		return invalid(i, "MISSING_FIELD", "target.kind is required")
	}
	if !slices.Contains(attachable, *tg.Kind) {
		return invalid(i, "BAD_TARGET", "target.kind is %q; a project's call attaches documents to a project, task, status, wait, wait_close or dependency_change", *tg.Kind)
	}
	read.target = *tg.Kind
	var err error
	if read.target == "task" {
		read.task, err = r.taskKey(i, "target.id", tg.ID)
	} else {
		read.record, err = idOf(i, "target.id", tg.ID)
	}
	return err
}

// documentsOf checks the documents op i attaches: the request's, each
// once.
func (r *reader) documentsOf(i int, o op) error {
	for j, d := range o.docs {
		if !r.documents[d] {
			return invalid(i, "UNKNOWN_DOCUMENT_REF", "documents[%d] is %q, which is not one of the call's documents", j, d)
		}
		if slices.Contains(o.docs[:j], d) {
			return invalid(i, "DUPLICATE_REF", "the op names document %q twice", d)
		}
		r.uses[d] = append(r.uses[d], o.kinds()...)
	}
	return nil
}
