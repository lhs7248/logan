-- Stop writers first. Existing records need workbench-migrate -direction index.
ALTER TABLE wb_event
  ADD COLUMN page_key VARBINARY(256) NULL,
  ADD COLUMN search_text LONGBLOB NULL,
  ADD COLUMN event_level BLOB NULL,
  ADD COLUMN event_module LONGBLOB NULL,
  ADD COLUMN event_type LONGBLOB NULL,
  ADD COLUMN log_type LONGBLOB NULL,
  ADD COLUMN attempt_id LONGBLOB NULL,
  ADD UNIQUE KEY event_page (namespace, project_id, run_id, page_key);
