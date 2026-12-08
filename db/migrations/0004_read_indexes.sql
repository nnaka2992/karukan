-- migrate:up
-- The indexes the reads (db/queries/reads_*.sql) look rows up by, beyond
-- the primary keys and unique constraints of 0001:
--   - a project's tasks, in the order of their ids: the lists of a
--     project's tasks and ready tasks, a page at a time, and its WIP count;
--   - a task's children;
--   - the tasks that depend on a task, and the latest change of each pair
--     (the primary key leads with the task that depends).
CREATE INDEX tasks_project_id_id_idx ON tasks (project_id, id);
CREATE INDEX task_parents_parent_id_idx ON task_parents (parent_id);
CREATE INDEX dependency_changes_depends_on_idx ON dependency_changes (depends_on, task_id, id);

-- migrate:down
-- Forward only: a migration is undone by a new one, or from a backup.
