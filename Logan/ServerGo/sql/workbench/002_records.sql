-- Apply after 001_state.sql. Convert existing namespaces offline with workbench-migrate.
CREATE TABLE IF NOT EXISTS wb_object (
  namespace VARBINARY(128) NOT NULL,
  kind VARBINARY(128) NOT NULL,
  key_hash BINARY(32) NOT NULL,
  object_key BLOB NOT NULL,
  project_id VARBINARY(512) NOT NULL,
  payload LONGBLOB NOT NULL,
  PRIMARY KEY (namespace, kind, key_hash),
  KEY project_kind (namespace, project_id, kind)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS wb_run LIKE wb_object;
CREATE TABLE IF NOT EXISTS wb_event (
  namespace VARBINARY(128) NOT NULL,
  kind VARBINARY(128) NOT NULL,
  key_hash BINARY(32) NOT NULL,
  object_key BLOB NOT NULL,
  project_id VARBINARY(512) NOT NULL,
  payload LONGBLOB NOT NULL,
  run_id VARBINARY(128) GENERATED ALWAYS AS (JSON_UNQUOTE(JSON_EXTRACT(CONVERT(payload USING utf8mb4), '$.runId'))) STORED,
  line_no BIGINT GENERATED ALWAYS AS (JSON_EXTRACT(CONVERT(payload USING utf8mb4), '$.line')) STORED,
  PRIMARY KEY (namespace, kind, key_hash),
  KEY run_line (namespace, project_id, run_id, line_no, key_hash)
) ENGINE=InnoDB;
CREATE TABLE IF NOT EXISTS wb_audit LIKE wb_object;
CREATE TABLE IF NOT EXISTS wb_receipt LIKE wb_object;
CREATE TABLE IF NOT EXISTS wb_raw LIKE wb_object;
