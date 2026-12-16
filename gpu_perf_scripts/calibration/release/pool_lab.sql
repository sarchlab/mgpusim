-- Upgrade an existing pool before deploying the new worker code.
ALTER TABLE mi300x.task ADD COLUMN IF NOT EXISTS lab_only boolean NOT NULL DEFAULT false;
