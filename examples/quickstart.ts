// The API calls of the quick start in the README, as one program. It
// defines a workflow and creates a project with two tasks. One task depends
// on the other. It shows a change that karukan refuses, moves the tasks, and
// reads them back.
//
// Node.js runs it with its built-in type stripping, without dependencies and
// without a build step, at the version in the requirements of the README:
//
//   node examples/quickstart.ts
//
// These variables configure it:
//
//   KARUKAN_URL              the server, by default http://localhost:8080
//   KARUKAN_TLS_CA           a PEM file of the CAs to trust for the server,
//                            instead of the CAs bundled with Node.js and
//                            those in NODE_EXTRA_CA_CERTS
//   KARUKAN_TLS_CLIENT_CERT  the client's certificate, in PEM, for a server
//                            that requires client certificates
//   KARUKAN_TLS_CLIENT_KEY   the key of that certificate, in PEM

import { readFileSync } from "node:fs";
import { request as httpRequest, type IncomingMessage } from "node:http";
import { request as httpsRequest } from "node:https";
import { env } from "node:process";
import { setTimeout as sleep } from "node:timers/promises";

const baseURL = (env.KARUKAN_URL ?? "http://localhost:8080").replace(/\/+$/, "");
const read = (file: string | undefined) => (file ? readFileSync(file) : undefined);
const tls = { ca: read(env.KARUKAN_TLS_CA), cert: read(env.KARUKAN_TLS_CLIENT_CERT), key: read(env.KARUKAN_TLS_CLIENT_KEY) };

// The requests and responses that this program uses. api/openapi.yaml
// describes all of them.

type StateInput = { ref: string; name: string };
type Condition = { state: string; relation: "dependency" | "child" };
type VersionRequest = {
  states: StateInput[];
  initial_state: string;
  transitions: [string, string][];
  conditions?: Condition[];
  blocked_states?: string[];
  finished_states?: string[];
  wip_states?: string[];
  max_depth?: number;
  sibling_only_dependencies?: boolean;
};
type Created = { id: string; documents?: Record<string, string> };
type Registered = { id: string; states: Record<string, string> };

type Operation =
  | { op: "create_task"; ref: string; version: string; parent?: string }
  | { op: "transition"; task: string; to_state: string }
  | { op: "add_dependency"; task: string; depends_on: string };
type ChangesRequest = { operations: Operation[] };
type Result = {
  op: number;
  task?: string;
  status?: string;
  wait?: string;
  wait_close?: string;
  dependency_change?: string;
};
type ChangesResponse = { documents?: Record<string, string>; results: Result[] };

type ReadyTasks = { tasks: string[]; next_page_token?: string };
type Task = {
  id: string;
  workflow: string;
  status: string;
  version: string;
  state: string;
  parent: string | null;
  children: string[];
  dependencies: string[];
  dependents: string[];
  open_waits: string[];
  documents: string[];
};
type WIP = { count: number; limit: number | null };

// An error, as RFC 9457 problem details in application/problem+json.
type Violation = {
  rule: string;
  op?: number;
  task?: string;
  state?: string;
  related?: { task: string; state?: string };
  count?: number;
  limit?: number;
};
type Problem = {
  type: string;
  title: string;
  status: number;
  detail?: string;
  code?: string;
  op?: number;
  violations?: Violation[];
};

// An answer is the body of a success, or the problem of a refusal.
type Answer<T> =
  | { ok: true; status: number; body: T }
  | { ok: false; status: number; problem: Problem };

// uuidv7 makes a UUID version 7, as RFC 9562 defines it. It holds a 48-bit
// Unix time in milliseconds, the version 7, the variant 10, and random bits.
// karukan accepts a new idempotency key only when its time is within 5
// minutes of the database's clock.
function uuidv7(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  const ms = Date.now();
  const view = new DataView(bytes.buffer);
  view.setUint16(0, Math.floor(ms / 2 ** 32));
  view.setUint32(2, ms % 2 ** 32);
  bytes[6] = 0x70 | (bytes[6] & 0x0f);
  bytes[8] = 0x80 | (bytes[8] & 0x3f);
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join("-");
}

// Reply is a whole HTTP response: its status, its content type, and its body.
type Reply = { status: number; type: string; text: string };

// exchange sends one request and reads its whole response. It uses HTTP or
// HTTPS as baseURL says, with the TLS files given. It fails when the
// connection breaks before the response ends. It uses node:http and node:https
// because they take a client certificate. Node's fetch takes none without a
// dependency.
function exchange(method: string, path: string, headers: Record<string, string>, body?: string): Promise<Reply> {
  const url = new URL(baseURL + path);
  const request = url.protocol === "https:" ? httpsRequest : httpRequest;
  return new Promise((resolve, reject) => {
    const req = request(url, { method, headers, ...tls }, (res: IncomingMessage) => {
      const chunks: Buffer[] = [];
      res.on("data", (chunk: Buffer) => chunks.push(chunk));
      res.on("end", () => {
        const type = res.headers["content-type"] ?? "";
        resolve({ status: res.statusCode ?? 0, type, text: Buffer.concat(chunks).toString() });
      });
      res.on("error", reject);
      res.on("close", () => {
        if (!res.complete) reject(new Error(`${method} ${path}: the connection was lost during the answer`));
      });
    });
    req.on("error", reject);
    req.end(body);
  });
}

// send sends a request. It sends the request again after a 503, and after a
// connection that broke before the response or during its body. karukan writes
// nothing for a request that got a 503. A write keeps its idempotency key on
// every attempt, so a retry never applies a write twice. If karukan wrote
// the first attempt, the retry gets the stored response.
async function send<T>(method: "GET" | "POST", path: string, body?: unknown): Promise<Answer<T>> {
  const headers: Record<string, string> = {};
  if (method === "POST") {
    headers["Content-Type"] = "application/json";
    headers["Idempotency-Key"] = uuidv7();
  }
  const text = body === undefined ? undefined : JSON.stringify(body);
  const attempts = 5;
  for (let attempt = 1; ; attempt++) {
    let reply: Reply;
    try {
      reply = await exchange(method, path, headers, text);
    } catch (error) {
      if (attempt === attempts) throw error;
      await sleep(attempt * 1000);
      continue;
    }
    if (reply.status === 503 && attempt < attempts) {
      await sleep(attempt * 1000);
      continue;
    }
    return answer<T>(reply);
  }
}

// answer reads a reply: JSON for a success, and problem details for an error.
function answer<T>(reply: Reply): Answer<T> {
  if (reply.type.startsWith("application/problem+json")) {
    return { ok: false, status: reply.status, problem: JSON.parse(reply.text) as Problem };
  }
  if (reply.status >= 300 || !reply.type.startsWith("application/json")) {
    throw new Error(`${reply.status} ${reply.type}: ${reply.text}`);
  }
  return { ok: true, status: reply.status, body: JSON.parse(reply.text) as T };
}

// must returns the body of a success, and throws on a refusal.
function must<T>(a: Answer<T>): T {
  if (!a.ok) {
    throw new Error(`${a.status} ${a.problem.type} ${a.problem.code ?? ""}: ${JSON.stringify(a.problem)}`);
  }
  return a.body;
}

const post = <T>(path: string, body: unknown) => send<T>("POST", path, body);
const get = <T>(path: string) => send<T>("GET", path);

// names maps the ids that this program makes to names, for its output.
const names = new Map<string, string>();
const name = (id: string) => names.get(id) ?? id;

// 1. Create a workflow and its first version, with the states To do, In
// progress, and Done. A task can be in progress only while every task that it
// depends on is done. Tasks in progress count as work in progress.
const workflow = must(await post<Created>("/workflows", {}));
console.log(`Workflow ${workflow.id}`);

const states: StateInput[] = [
  { ref: "todo", name: "To do" },
  { ref: "doing", name: "In progress" },
  { ref: "done", name: "Done" },
];
const version = must(
  await post<Registered>(`/workflows/${workflow.id}/versions`, {
    states,
    initial_state: "todo",
    transitions: [
      ["todo", "doing"],
      ["doing", "done"],
    ],
    conditions: [{ state: "doing", relation: "dependency" }],
    finished_states: ["done"],
    wip_states: ["doing"],
  } satisfies VersionRequest),
);
console.log(`Version ${version.id}`);
for (const state of states) {
  names.set(version.states[state.ref], state.ref);
  console.log(`  state ${state.ref} (${state.name}) ${version.states[state.ref]}`);
}
const { doing, done } = version.states;

// 2. Create a project with two tasks, where build depends on design. In a
// request, the ref of a create_task names the new task.
const project = must(await post<Created>("/projects", {}));
console.log(`Project ${project.id}`);

const created = must(
  await post<ChangesResponse>(`/projects/${project.id}/changes`, {
    operations: [
      { op: "create_task", ref: "design", version: version.id },
      { op: "create_task", ref: "build", version: version.id },
      { op: "add_dependency", task: "build", depends_on: "design" },
    ],
  } satisfies ChangesRequest),
);
const design = created.results[0].task;
const build = created.results[1].task;
if (design === undefined || build === undefined) throw new Error("create_task returned no task");
names.set(design, "design");
names.set(build, "build");
console.log(`Created design ${design} and build ${build}; build depends on design`);

const ready = must(await get<ReadyTasks>(`/projects/${project.id}/ready-tasks`));
console.log(`Ready to start: ${ready.tasks.map(name).join(", ")}`);

// 3. Try to start build. The condition on In progress refuses the move,
// because design is not done. karukan lists every violation and writes
// nothing.
const transition = (task: string, toState: string): ChangesRequest => ({
  operations: [{ op: "transition", task, to_state: toState }],
});
const refused = await post<ChangesResponse>(`/projects/${project.id}/changes`, transition(build, doing));
if (refused.ok || refused.problem.type !== "/problems/rule-violation") {
  throw new Error(`starting build was not refused for its rules: ${JSON.stringify(refused)}`);
}
for (const v of refused.problem.violations ?? []) {
  const related = v.related === undefined ? "" : `: ${name(v.related.task)} is in ${name(v.related.state ?? "")}`;
  console.log(`Refused with ${refused.status}, ${v.rule} on ${name(v.task ?? "")}${related}`);
}
if (refused.problem.violations?.[0]?.rule !== "W4_DEPENDENCY") {
  throw new Error(`expected W4_DEPENDENCY: ${JSON.stringify(refused.problem)}`);
}

// 4. Finish design in two requests, because one request changes the state
// of a task at most once. Then start build.
for (const [task, toState] of [
  [design, doing],
  [design, done],
  [build, doing],
]) {
  const moved = must(await post<ChangesResponse>(`/projects/${project.id}/changes`, transition(task, toState)));
  console.log(`Moved ${name(task)} to ${name(toState)}: status row ${moved.results[0].status}`);
}

// 5. Read build and the work in progress of the project.
const task = must(await get<Task>(`/projects/${project.id}/tasks/${build}`));
console.log(`build is in ${name(task.state)} and depends on ${task.dependencies.map(name).join(", ")}`);
const wip = must(await get<WIP>(`/projects/${project.id}/wip`));
console.log(`Work in progress: ${wip.count}, limit: ${wip.limit ?? "none"}`);
