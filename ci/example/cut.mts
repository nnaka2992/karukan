// A proxy for CI's example job. It passes every request to karukan, and
// cuts the connection of the first answer to each request halfway through
// its body, after the status and the headers have arrived. A request is the
// same request again when it has the same idempotency key, or, for a read,
// the same path. examples/quickstart.ts must send each request again, a
// write with the same key, and still finish. Each cut is printed on
// standard error.
//
//   UPSTREAM=http://localhost:8080 PORT=8081 node ci/example/cut.mts

import { createServer } from "node:http";
import { env } from "node:process";

const upstream = env.UPSTREAM ?? "http://localhost:8080";
const port = Number(env.PORT ?? "8081");
const seen = new Set<string>();

createServer(async (request, response) => {
  const chunks: Buffer[] = [];
  for await (const chunk of request) chunks.push(chunk as Buffer);
  const headers: Record<string, string> = {};
  for (const name of ["content-type", "idempotency-key"]) {
    const value = request.headers[name];
    if (typeof value === "string") headers[name] = value;
  }
  const answer = await fetch(upstream + request.url, {
    method: request.method,
    headers,
    body: request.method === "POST" ? Buffer.concat(chunks) : undefined,
  });
  const payload = Buffer.from(await answer.arrayBuffer());
  response.writeHead(answer.status, {
    "Content-Type": answer.headers.get("Content-Type") ?? "",
    "Content-Length": payload.length,
  });
  const id = headers["idempotency-key"] ?? `${request.method} ${request.url}`;
  if (seen.has(id)) {
    response.end(payload);
    return;
  }
  seen.add(id);
  const half = Math.floor(payload.length / 2);
  console.error(`cut ${request.method} ${request.url}: ${answer.status}, ${half} of ${payload.length} bytes`);
  response.write(payload.subarray(0, half), () => response.socket?.destroy());
}).listen(port);
