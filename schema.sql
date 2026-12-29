CREATE TABLE IF NOT EXISTS ai_budget (
 period date NOT NULL,
 provider text NOT NULL,
 reserved bigint NOT NULL DEFAULT 0 CHECK(reserved>=0),
 charged bigint NOT NULL DEFAULT 0 CHECK(charged>=0),
 PRIMARY KEY(period,provider)
);
CREATE TABLE IF NOT EXISTS ai_attempt (
 request_id uuid NOT NULL,
 provider text NOT NULL,
 period date NOT NULL,
 workload text NOT NULL,
 model text NOT NULL,
 binding bytea,
 state text NOT NULL DEFAULT 'pending',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 reserved bigint NOT NULL CHECK(reserved>0),
 charged bigint NOT NULL DEFAULT 0,
 input_tokens bigint NOT NULL DEFAULT 0,
 output_tokens bigint NOT NULL DEFAULT 0,
 status integer NOT NULL DEFAULT 0,
 PRIMARY KEY(request_id,provider),
 FOREIGN KEY(period,provider) REFERENCES ai_budget(period,provider)
);
CREATE INDEX IF NOT EXISTS ai_attempt_report ON ai_attempt(period,workload,provider);

-- Migrate before updating inference, then deploy the attributing sidecar.
-- Older writers and historical attempts leave this optional pseudonym null.
ALTER TABLE ai_attempt ADD COLUMN IF NOT EXISTS actor text
 CHECK (actor IS NULL OR (workload = 'webui' AND actor ~ '^[a-f0-9]{64}$'));

-- One device, one approved operation. No document payload, local path or credential.
CREATE TABLE IF NOT EXISTS ai_worker_job (
 job_id uuid PRIMARY KEY,
 source_id text NOT NULL CHECK (source_id ~ '^[a-f0-9]{64}$'),
 actor text NOT NULL CHECK (actor ~ '^[a-f0-9]{64}$'),
 session_binding text NOT NULL CHECK (session_binding ~ '^[a-f0-9]{64}$'),
 state text NOT NULL CHECK (state IN ('queued','claimed','running','completed','failed','expired','unknown')),
 file_count integer NOT NULL DEFAULT 0,
 created_at bigint NOT NULL,
 started_at bigint NOT NULL DEFAULT 0,
 updated_at bigint NOT NULL,
 CHECK (created_at > 0 AND updated_at >= created_at),
 CHECK (started_at = 0 OR started_at BETWEEN created_at AND updated_at),
 CHECK (state NOT IN ('running','completed','unknown') OR started_at > 0),
 CHECK (state NOT IN ('queued','claimed','expired') OR started_at = 0),
 CHECK (CASE WHEN state='completed' THEN file_count BETWEEN 1 AND 200 ELSE file_count=0 END)
);
REVOKE ALL ON ai_worker_job FROM PUBLIC;
CREATE UNIQUE INDEX IF NOT EXISTS ai_worker_active ON ai_worker_job ((1))
 WHERE state IN ('queued','claimed','running');
CREATE UNIQUE INDEX IF NOT EXISTS ai_worker_source ON ai_worker_job (source_id)
 WHERE state <> 'expired';

-- Zero identifies legacy audio jobs. Print approvals never acquire a new lease.
ALTER TABLE ai_worker_job ADD COLUMN IF NOT EXISTS print_until bigint NOT NULL DEFAULT 0
 CHECK (print_until >= 0);
