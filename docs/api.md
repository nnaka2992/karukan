# API conventions

These conventions apply to every endpoint. The [OpenAPI document](../api/openapi.yaml) describes each endpoint, with its limits, problems, and recorded examples.

## Requests and responses

A write uses `POST`, and a read uses `GET`, which also answers `HEAD`. A search, which finds records by their documents, uses `POST` and writes nothing. karukan ignores the `Content-Type` of a request. It answers with `application/json`, or `application/problem+json` for an error. A value that does not exist is `null`, and an empty list is `[]`.

The body of a write is one JSON object, at least `{}`. karukan answers `400` with `BAD_JSON` in these cases:

- The body is empty, is not JSON, or is not an object.
- A member is not defined for the endpoint, or differs in case, such as `Target` for `target`.
- A value has the wrong type.
- A string or a member name contains U+0000.
- A number has more than 100 digits, an exponent beyond 400 in either direction, or a value too large for a 64-bit float.

Ids are UUIDv7s, in either case. A ref names a record that the request creates, so that the request can use the record before it has an id. A ref is a string that is not empty, and unique among the refs of its kind in the request. The ref of a task or a state must not be a UUID. The response gives the id of each ref, and karukan does not store refs.

## Idempotency keys

Every write needs an `Idempotency-Key` header, with a key that the client chooses: 1 to 255 characters from 0x20 to 0x7E, compared exactly, case included. Use a random UUID, version 4 or 7, for each new request.

| Request | Response |
| --- | --- |
| Without the header, or with an empty one | `KEY_MISSING` |
| With a key over 255 characters, or with a tab or a byte above 0x7E inside it | `KEY_INVALID` |
| With another control character in the header | A plain-text `400` from the HTTP server, before karukan reads the request |
| With a stored key and the same content | The stored response. Nothing more is written. |
| With a stored key and other content | `422` with the type `/problems/idempotency-key-reused` |
| With the key of a request in progress | The response of that request |

The content is the endpoint, the path, and the body as JSON, without the order of members and whitespace. karukan stores a key only for a request that succeeds, and keeps it for at least a day.

After a `503`, a timeout, or a lost connection, send the same request with the same key. If karukan wrote the first attempt, the retry gets the stored response. Otherwise, the retry runs the request. karukan never retries a request itself.

## Errors

Errors are [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem details. A refused request writes nothing. `code` names the check that refused the request, `op` the operation at fault, and `violations` every rule that the request breaks. Do not parse `detail`, because its wording can change.

karukan checks the request itself before it looks up the idempotency key, and the rules last. So a malformed request gets its own error, even with a used key.

## Pagination

The list endpoints return a page at a time, in id order, which is the order of creation. Each page but the last has a `next_page_token`. Pass it unchanged as `page_token` to get the next page. A token stays valid, and a walk through the pages returns no item twice. An item that commits during a walk can be missed. A search's token works with the same search only, and with `sort`, a record that gets a document during a walk can come twice or be missed.

Each `GET` and search reads one snapshot of the database, so a response never mixes records from before and after a write.

For the time limits, see [Timeouts](configuration.md#timeouts).
