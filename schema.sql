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
