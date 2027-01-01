-- Existing aliases must be reconciled by the operator before enforcing uniqueness.
CREATE INDEX r2_objects_physical_idx ON r2_objects(physical_bucket_id, physical_key);
CREATE INDEX r2_objects_recent_idx ON r2_objects(state, last_modified DESC, object_key);
CREATE TABLE r2_file_job_items (
    job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    destination INTEGER NOT NULL,
    object_key TEXT NOT NULL,
    object_id TEXT NOT NULL,
    copied_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(job_id, destination, object_key)
) WITHOUT ROWID;

CREATE TRIGGER r2_file_job_finished AFTER UPDATE OF status ON jobs
WHEN NEW.status IN ('succeeded','failed') AND NEW.type IN ('r2.files.move','r2.files.delete')
BEGIN
    DELETE FROM r2_file_job_items WHERE job_id=NEW.id;
END;
