-- Idempotency keys (internal/call).

-- LookupRequest reads a key's stored request: no row for a new key.
-- name: LookupRequest :one
SELECT digest, response FROM requests WHERE key = sqlc.arg(key);

-- InsertRequest stores a key's first response. A call that committed the key
-- meanwhile makes it insert nothing (0 rows), after waiting for that call to
-- end.
-- name: InsertRequest :execrows
INSERT INTO requests (key, digest, response)
VALUES (sqlc.arg(key), sqlc.arg(digest), sqlc.arg(response))
ON CONFLICT DO NOTHING;
