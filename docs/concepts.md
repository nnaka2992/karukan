# Concepts

karukan stores a kanban board as a project of tasks. Each task follows a version of a workflow. karukan applies each change to a project whole, or refuses all of it. The [OpenAPI document](../api/openapi.yaml) describes each endpoint and each rule code.

## Workflows and versions

A workflow is a sequence of versions, and a version never changes. To change a workflow, register a new version, and move tasks to it with `move_version`.

| Part of a version | Meaning |
| --- | --- |
| `states` | The states, with names unique in the version. A state named by the id of an earlier version's state keeps that id. |
| `initial_state` | The state of every new task. |
| `transitions` | The allowed moves, as `[from, to]` pairs. |
| `finished_states` | The states where the work is done. A version needs at least one, and every state must lead to one (R3). |
| `blocked_states` | The states where a task waits. A task can be in one only with an open wait or an unfinished dependency (W5). Each needs a transition to a state that is not blocked (R2). |
| `conditions` | Pairs of a state and a relation, `dependency` or `child`. A task in the state needs every related task to be finished in that task's own current version (W4). |
| `wip_states` | The states that count as [work in progress](#work-in-progress). |
| `max_depth` | Optional. The deepest level of subtasks. A task without a parent is at depth 1. |
| `sibling_only_dependencies` | When `true`, a task can depend only on a task with the same parent. |

## Projects and tasks

A project groups tasks of any workflows. A task keeps its workflow and its parent for its whole life. Its current version and state are those of its latest status row. Creating a task writes the first row, and each `transition` or `move_version` adds one. An archived project refuses every write until it is unarchived (PROJECT_ARCHIVED), but reads and searches still work.

A wait records that a task waits for something outside the board. A request can close it once. A dependency exists while the latest change for its pair of tasks is an addition. Dependencies cannot form a cycle (CYCLE), but karukan does not look for cycles through parents and children.

Your own data, such as titles and assignees, goes into documents, which are JSON values that you attach to records. Each document must match a content schema that you register first. Documents never change, so to update one, attach a new document.

## Changes

`POST /projects/{project}/changes` applies a list of operations in order, in one transaction. The operations are `create_task`, `transition`, `move_version`, `open_wait`, `close_wait`, `add_dependency`, `remove_dependency`, and `attach_documents`. In the request, the `ref` of a `create_task` names the new task.

A request changes the state of a task at most once, and the dependency between two tasks at most once. karukan checks the rules of each operation as it applies the operation. It checks W4, W5, CYCLE, and the WIP limits on the result, so one request can make changes that are valid only together. W4 and W5 apply to each task that the request wrote, and to the dependents and the parent of each task whose state changed. For example, finishing a dependency breaks W5_BLOCKED_NO_REASON for a task that the dependency alone kept blocked.

A refusal lists every violation, except for STATE_NOT_IN_VERSION, VERSION_UNCHANGED, STATE_REQUIRED, and WAIT_ALREADY_CLOSED. These rules stop the request, and the refusal holds only that violation. The `op` of a violation is the index of an operation, from 0:

- W2, the W3 rules, the rules that stop the request, and DEP_ALTERNATION name their own operation. CYCLE and SIBLING name the `add_dependency`, and DEPTH names the `create_task`.
- W4 and W5 name the last operation that wrote a record of the task or of a related task. For W5_BLOCKED_NO_REASON, every dependency of the task is a related task.
- WIP_PROJECT and WIP_GLOBAL name the last operation that brought a task into the count.

## Ready tasks

A task is ready when it is in the initial state of its current version, and every task that it depends on is finished. `POST /projects/{project}/tasks/search` with `{"ready": true}` lists the ready tasks in the order of creation.

## Work in progress

A task is work in progress while its state is a WIP state of its current version and its project is not archived. Each project, and the whole installation, can have a WIP limit. The latest setting is in force, and a limit of 0 stops new work. There is no limit until the first setting, and no request removes one. To lift a limit, set a large one. karukan refuses only a request that raises a count above its limit. Unarchiving a project is never refused for a limit.
