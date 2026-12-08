// The board of the MCP demo (mcp.tape), written through the HTTP API: a
// workflow whose Done needs every dependency finished, and a project with
// two tasks, where "Release 1.4" depends on "Fix login redirect". It prints
// the project's id on standard output, and what it made on standard error.
//
// Node.js runs it with its built-in type stripping, without dependencies and
// without a build step, at the version in the requirements of the README:
//
//   KARUKAN_PROJECT=$(node docs/demo/seed.mts)
//
// KARUKAN_URL is the server, by default http://localhost:8080.

import { env, stderr } from "node:process";

const baseURL = (env.KARUKAN_URL ?? "http://localhost:8080").replace(/\/+$/, "");

type Created = { id: string };
type Registered = { id: string; states: Record<string, string> };
type ChangesResponse = { results: { task?: string }[] };

// post sends one write, with a new idempotency key, and returns the body of
// its success. It throws on any other answer.
async function post<T>(path: string, body: unknown): Promise<T> {
  const response = await fetch(baseURL + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": crypto.randomUUID() },
    body: JSON.stringify(body),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`POST ${path}: ${response.status} ${text}`);
  return JSON.parse(text) as T;
}

const log = (line: string) => stderr.write(line + "\n");

// 1. The content schema of the tasks' documents: a title.
const schema = await post<Created>("/content-schemas", {
  target: "task",
  schema: {
    $schema: "https://json-schema.org/draft/2020-12/schema",
    type: "object",
    properties: { title: { type: "string", minLength: 1 } },
    required: ["title"],
    additionalProperties: false,
  },
});
log(`Content schema ${schema.id}`);

// 2. A workflow and its first version: Todo, In progress, Done. A task can
// be in Done only while every task that it depends on is finished.
const workflow = await post<Created>("/workflows", {});
const version = await post<Registered>(`/workflows/${workflow.id}/versions`, {
  states: [
    { ref: "todo", name: "Todo" },
    { ref: "doing", name: "In progress" },
    { ref: "done", name: "Done" },
  ],
  initial_state: "todo",
  transitions: [
    ["todo", "doing"],
    ["doing", "done"],
  ],
  conditions: [{ state: "done", relation: "dependency" }],
  finished_states: ["done"],
});
log(`Workflow ${workflow.id}, version ${version.id}`);

// 3. A project with the two tasks, each with its title, where the release
// depends on the fix. Then the release starts: In progress has no
// condition. A request changes the state of a task at most once, so the
// release moves in a request of its own.
const project = await post<Created>("/projects", {});
const created = await post<ChangesResponse>(`/projects/${project.id}/changes`, {
  documents: [
    { ref: "fix", schema_id: schema.id, content: { title: "Fix login redirect" } },
    { ref: "release", schema_id: schema.id, content: { title: "Release 1.4" } },
  ],
  operations: [
    { op: "create_task", ref: "fix", version: version.id, documents: ["fix"] },
    { op: "create_task", ref: "release", version: version.id, documents: ["release"] },
    { op: "add_dependency", task: "release", depends_on: "fix" },
  ],
});
const [fix, release] = created.results.map((r) => r.task);
if (fix === undefined || release === undefined) throw new Error("create_task returned no task");
await post<ChangesResponse>(`/projects/${project.id}/changes`, {
  operations: [{ op: "transition", task: release, to_state: version.states.doing }],
});
log(`Project ${project.id}: "Fix login redirect" ${fix} in Todo, "Release 1.4" ${release} in In progress`);

console.log(project.id);
