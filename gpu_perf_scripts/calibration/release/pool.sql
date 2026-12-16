-- Apply once as the report database owner after calibration-report 0006.
-- The existing ingest role retains exactly its previous privileges in cr.
BEGIN;
CREATE SCHEMA mi300x;
CREATE TABLE mi300x.pool (
    run_key text PRIMARY KEY REFERENCES cr.runs(key) ON DELETE CASCADE,
    revision text NOT NULL,
    manifest text NOT NULL,
    deadline timestamptz NOT NULL,
    closed boolean NOT NULL DEFAULT false
);

CREATE TABLE mi300x.task (
    run_key text REFERENCES mi300x.pool ON DELETE CASCADE,
    series integer,
    position integer,
    case_index integer NOT NULL,
    sample text NOT NULL,
    fingerprint text NOT NULL,
    family text NOT NULL,
    axes bigint[] NOT NULL,
    breadth integer NOT NULL,
    estimate real,
    ready_at timestamptz,
    token uuid,
    lease timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    lab_only boolean NOT NULL DEFAULT false,
    needs_full boolean NOT NULL DEFAULT false,
    cause text,
    outcome text,
    seconds real,
    PRIMARY KEY (run_key, series, position),
    UNIQUE (run_key, token),
    CHECK (outcome IN ('complete','failed','verification_failed','unsupported','skipped','timeout'))
);
CREATE INDEX task_ready ON mi300x.task (run_key, breadth, needs_full DESC, estimate, ready_at)
    WHERE ready_at IS NOT NULL AND outcome IS NULL AND lease IS NULL;
CREATE INDEX task_age ON mi300x.task (run_key, ready_at)
    WHERE ready_at IS NOT NULL AND outcome IS NULL AND lease IS NULL;
CREATE INDEX task_expiry ON mi300x.task (run_key, lease)
    WHERE lease IS NOT NULL;
CREATE INDEX task_family ON mi300x.task (run_key, family);
CREATE INDEX task_history ON mi300x.task (fingerprint)
    WHERE outcome = 'complete';

GRANT USAGE ON SCHEMA mi300x TO cr_ingest;
GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA mi300x TO cr_ingest;
COMMIT;
