-- The reads of documents and definitions (internal/api/reads*.go), one
-- statement each. Lists are ordered by id. A content schema is read with
-- GetContentSchema (definitions.sql).

-- name: ReadDocument :one
SELECT d.schema_id, d.content FROM documents AS d WHERE d.id = sqlc.arg(document);

-- name: ReadWorkflow :one
SELECT w.id,
  ARRAY(SELECT wd.document_id FROM workflow_documents AS wd WHERE wd.workflow_id = w.id ORDER BY wd.document_id)::uuid[] AS documents,
  ARRAY(SELECT v.id FROM versions AS v WHERE v.workflow_id = w.id ORDER BY v.id)::uuid[] AS versions
FROM workflows AS w
WHERE w.id = sqlc.arg(workflow);

-- ReadVersion reads a version's whole definition: no row, the workflow is
-- not there; a row with no version id, the version is not the workflow's.
-- The states, transitions and conditions are JSON arrays, in the shape a
-- version is registered with.
-- name: ReadVersion :one
SELECT v.id, v.initial_state,
  COALESCE((SELECT jsonb_agg(jsonb_build_object('id', s.state_id, 'name', s.name) ORDER BY s.state_id)
              FROM version_states AS s WHERE s.version_id = v.id), '[]')::jsonb AS states,
  COALESCE((SELECT jsonb_agg(jsonb_build_array(x.from_state, x.to_state) ORDER BY x.from_state, x.to_state)
              FROM transitions AS x WHERE x.version_id = v.id), '[]')::jsonb AS transitions,
  COALESCE((SELECT jsonb_agg(jsonb_build_object('state', c.state_id, 'relation', c.relation) ORDER BY c.state_id, c.relation)
              FROM conditions AS c WHERE c.version_id = v.id), '[]')::jsonb AS conditions,
  ARRAY(SELECT b.state_id FROM blocked_states AS b WHERE b.version_id = v.id ORDER BY b.state_id)::uuid[] AS blocked_states,
  ARRAY(SELECT f.state_id FROM finished_states AS f WHERE f.version_id = v.id ORDER BY f.state_id)::uuid[] AS finished_states,
  ARRAY(SELECT ws.state_id FROM wip_states AS ws WHERE ws.version_id = v.id ORDER BY ws.state_id)::uuid[] AS wip_states,
  dl.max_depth,
  EXISTS (SELECT FROM version_sibling_only_dependencies AS so WHERE so.version_id = v.id) AS sibling_only_dependencies,
  ARRAY(SELECT vd.document_id FROM version_documents AS vd WHERE vd.version_id = v.id ORDER BY vd.document_id)::uuid[] AS documents
FROM workflows AS w
LEFT JOIN versions AS v ON v.workflow_id = w.id AND v.id = sqlc.arg(version)
LEFT JOIN version_depth_limits AS dl ON dl.version_id = v.id
WHERE w.id = sqlc.arg(workflow);
