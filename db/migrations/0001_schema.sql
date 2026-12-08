-- migrate:up
-- karukan's records: the API specification's DDL (2026-12-07).
-- Every foreign key is DEFERRABLE INITIALLY DEFERRED (checked at commit).
-- Rows are only ever added: the service's role has SELECT and INSERT only.

-- Documents: the users' own content. The engine never reads inside them.
CREATE TYPE content_target AS ENUM (
  'workflow', 'version', 'project', 'task', 'status', 'wait', 'wait_close', 'dependency_change');
CREATE TABLE content_schemas (
  id     uuid           NOT NULL DEFAULT uuidv7(),
  target content_target NOT NULL,
  schema jsonb          NOT NULL,
  PRIMARY KEY (id));
CREATE TABLE documents (
  id        uuid  NOT NULL DEFAULT uuidv7(),
  schema_id uuid  NOT NULL REFERENCES content_schemas (id) DEFERRABLE INITIALLY DEFERRED,
  content   jsonb NOT NULL,
  PRIMARY KEY (id));

-- Definitions: workflows and their versions. A version never changes once
-- registered.
CREATE TABLE workflows (
  id          uuid NOT NULL DEFAULT uuidv7(),
  PRIMARY KEY (id));
CREATE TABLE versions (
  workflow_id   uuid NOT NULL REFERENCES workflows (id) DEFERRABLE INITIALLY DEFERRED,
  id            uuid NOT NULL DEFAULT uuidv7(),
  initial_state uuid NOT NULL,
  PRIMARY KEY (workflow_id, id),
  UNIQUE (id));
-- A version's tables have no workflow_id: the workflow is versions.workflow_id
-- (versions.id is unique).
CREATE TABLE version_states (
  version_id  uuid NOT NULL REFERENCES versions (id) DEFERRABLE INITIALLY DEFERRED,
  state_id    uuid NOT NULL,  -- the same across a workflow's versions
  name        text NOT NULL,  -- each version's own
  PRIMARY KEY (version_id, state_id),
  UNIQUE (version_id, name));
ALTER TABLE versions ADD FOREIGN KEY (id, initial_state)
  REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED;
CREATE TABLE transitions (
  version_id  uuid NOT NULL,
  from_state  uuid NOT NULL,
  to_state    uuid NOT NULL,
  PRIMARY KEY (version_id, from_state, to_state),
  FOREIGN KEY (version_id, from_state) REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (version_id, to_state)   REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED);
CREATE TYPE relation AS ENUM ('dependency', 'child');
CREATE TABLE conditions (  -- W4: while in the state, every dependency / child is in a finished state of its own version
  version_id  uuid     NOT NULL,
  state_id    uuid     NOT NULL,
  relation    relation NOT NULL,
  PRIMARY KEY (version_id, state_id, relation),
  FOREIGN KEY (version_id, state_id) REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE blocked_states (
  version_id  uuid NOT NULL,
  state_id    uuid NOT NULL,
  PRIMARY KEY (version_id, state_id),
  FOREIGN KEY (version_id, state_id) REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED);
-- The states where a version's flow is finished (the Kanban Guide's
-- "finished"). W4 and W5 look a dependency's or child's state up in this set
-- of its own version. At registration the service checks that every state
-- reaches one of them by transitions (R3).
CREATE TABLE finished_states (
  version_id  uuid NOT NULL,
  state_id    uuid NOT NULL,
  PRIMARY KEY (version_id, state_id),
  FOREIGN KEY (version_id, state_id) REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE version_depth_limits (  -- no row: no limit on the depth
  version_id  uuid NOT NULL REFERENCES versions (id) DEFERRABLE INITIALLY DEFERRED,
  max_depth   int  NOT NULL CHECK (max_depth >= 1),
  PRIMARY KEY (version_id));
CREATE TABLE version_sibling_only_dependencies (  -- a row: dependencies only between siblings
  version_id  uuid NOT NULL REFERENCES versions (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (version_id));
CREATE TABLE wip_states (  -- the states counted as WIP, in the version a task is in now
  version_id  uuid NOT NULL,
  state_id    uuid NOT NULL,
  PRIMARY KEY (version_id, state_id),
  FOREIGN KEY (version_id, state_id) REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED);

-- Data
CREATE TABLE projects (
  id          uuid NOT NULL DEFAULT uuidv7(),
  PRIMARY KEY (id));
CREATE TABLE tasks (  -- in any registered workflow, chosen at creation and never changed
  id          uuid NOT NULL DEFAULT uuidv7(),
  project_id  uuid NOT NULL REFERENCES projects (id)  DEFERRABLE INITIALLY DEFERRED,
  workflow_id uuid NOT NULL REFERENCES workflows (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (id),
  UNIQUE (id, project_id),
  UNIQUE (id, workflow_id));
CREATE TABLE task_parents (  -- chosen at creation and never changed
  project_id uuid NOT NULL,
  task_id    uuid NOT NULL,
  parent_id  uuid NOT NULL,
  PRIMARY KEY (task_id),
  FOREIGN KEY (task_id, project_id)   REFERENCES tasks (id, project_id) DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (parent_id, project_id) REFERENCES tasks (id, project_id) DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE task_status (
  task_id     uuid NOT NULL,
  id          uuid NOT NULL DEFAULT uuidv7(),
  prev_id     uuid,  -- the latest row's id, set by the service; NULL only in a task's first row
  workflow_id uuid NOT NULL,
  version_id  uuid NOT NULL,
  state_id    uuid NOT NULL,
  PRIMARY KEY (task_id, id),
  UNIQUE (id),  -- task_status_documents points at a row by its id alone
  UNIQUE NULLS NOT DISTINCT (task_id, prev_id),
  CHECK (prev_id IS NULL OR id > prev_id),
  FOREIGN KEY (task_id, prev_id) REFERENCES task_status (task_id, id) DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (task_id, workflow_id) REFERENCES tasks (id, workflow_id) DEFERRABLE INITIALLY DEFERRED,
  -- The version is one of the task's workflow (versions), the state one of
  -- the version (version_states).
  FOREIGN KEY (workflow_id, version_id) REFERENCES versions (workflow_id, id) DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (version_id, state_id) REFERENCES version_states (version_id, state_id) DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE waits (
  task_id     uuid NOT NULL REFERENCES tasks (id) DEFERRABLE INITIALLY DEFERRED,
  id          uuid NOT NULL DEFAULT uuidv7(),
  PRIMARY KEY (task_id, id),
  UNIQUE (id));  -- wait_closes and wait_documents point at a wait by its id alone
CREATE TABLE wait_closes (  -- the task is the wait's
  wait_id     uuid NOT NULL REFERENCES waits (id) DEFERRABLE INITIALLY DEFERRED,
  id          uuid NOT NULL DEFAULT uuidv7(),
  PRIMARY KEY (wait_id),
  CHECK (id > wait_id));
CREATE TYPE dependency_change AS ENUM ('add', 'remove');
CREATE TABLE dependency_changes (  -- a pair's dependency is current when its latest row is an add
  -- change stays: reading add and remove from the rows' parity would read a
  -- duplicate (from a broken lock) silently as another meaning.
  project_id  uuid              NOT NULL,
  task_id     uuid              NOT NULL,
  depends_on  uuid              NOT NULL,
  id          uuid              NOT NULL DEFAULT uuidv7(),
  change      dependency_change NOT NULL,
  PRIMARY KEY (task_id, depends_on, id),
  UNIQUE (id),  -- dependency_change_documents points at a row by its id alone
  FOREIGN KEY (task_id, project_id)    REFERENCES tasks (id, project_id) DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (depends_on, project_id) REFERENCES tasks (id, project_id) DEFERRABLE INITIALLY DEFERRED);

-- WIP limits: a change adds a row, and the row with the largest id is the
-- limit now; no row, no limit. The id is made by the database after the WIP
-- lock is taken.
CREATE TABLE project_wip_limits (
  project_id uuid    NOT NULL REFERENCES projects (id) DEFERRABLE INITIALLY DEFERRED,
  id         uuid    NOT NULL DEFAULT uuidv7(),
  max_wip    integer NOT NULL CHECK (max_wip >= 0),
  PRIMARY KEY (project_id, id));
CREATE TABLE global_wip_limits (  -- all of karukan
  id      uuid    NOT NULL DEFAULT uuidv7(),
  max_wip integer NOT NULL CHECK (max_wip >= 0),
  PRIMARY KEY (id));

-- The documents of each record: any record has zero or more. Adding a row is
-- an update; which one is current is the users' to decide.
CREATE TABLE workflow_documents (
  workflow_id uuid NOT NULL REFERENCES workflows (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (workflow_id, document_id));
CREATE TABLE version_documents (
  version_id  uuid NOT NULL REFERENCES versions (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (version_id, document_id));
CREATE TABLE project_documents (
  project_id  uuid NOT NULL REFERENCES projects (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (project_id, document_id));
CREATE TABLE task_documents (
  task_id     uuid NOT NULL REFERENCES tasks (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (task_id, document_id));
CREATE TABLE task_status_documents (
  status_id   uuid NOT NULL REFERENCES task_status (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (status_id, document_id));
CREATE TABLE wait_documents (
  wait_id     uuid NOT NULL REFERENCES waits (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (wait_id, document_id));
CREATE TABLE wait_close_documents (
  wait_id     uuid NOT NULL REFERENCES wait_closes (wait_id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (wait_id, document_id));
CREATE TABLE dependency_change_documents (
  change_id   uuid NOT NULL REFERENCES dependency_changes (id) DEFERRABLE INITIALLY DEFERRED,
  document_id uuid NOT NULL REFERENCES documents (id) DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (change_id, document_id));

-- Idempotency keys: UUIDv7s the clients make. pg_partman makes and drops a
-- partition per day (0002_partman.sql).
CREATE TABLE requests (
  key      uuid  NOT NULL,  -- a new key is refused unless its time is within 5 minutes of the database's now() (the service)
  digest   bytea NOT NULL,  -- a hash of the request
  response jsonb NOT NULL,  -- the first response
  PRIMARY KEY (key)
) PARTITION BY RANGE (key);

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
