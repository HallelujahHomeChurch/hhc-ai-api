-- Apply separately via the reviewed migration identity. The NAS writer gets
-- SELECT, INSERT (id,actor,state,sealed), and UPDATE (state,outcome,updated_at)
-- only. Retention is separately reviewed; the writer cannot overwrite backups.
CREATE TABLE ledger.ai_nas_write (
    id uuid PRIMARY KEY,
    actor uuid NOT NULL,
    state text NOT NULL CHECK (state IN ('unknown', 'verified', 'conflict', 'stopped')),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 29 AND 131072),
    outcome bytea CHECK (outcome IS NULL OR octet_length(outcome) BETWEEN 29 AND 4096),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((state = 'verified') = (outcome IS NOT NULL))
);
REVOKE ALL ON ledger.ai_nas_write FROM PUBLIC;
