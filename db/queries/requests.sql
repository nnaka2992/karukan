-- Idempotency keys (internal/call).

-- LookupRequest reads a key's stored request, if any, with the database's
-- now() (the transaction's start), which a new key's time is checked against.
-- name: LookupRequest :one
SELECT now()::timestamptz AS now, r.digest, r.response
  FROM (SELECT) AS one
  LEFT JOIN requests AS r ON r.key = sqlc.arg(key)::uuid;

-- InsertRequest stores a key's first response. A call that committed the key
-- meanwhile makes it insert nothing (0 rows), after waiting for that call to
-- end.
-- name: InsertRequest :execrows
INSERT INTO requests (key, digest, response)
VALUES (sqlc.arg(key), sqlc.arg(digest), sqlc.arg(response))
ON CONFLICT DO NOTHING;
