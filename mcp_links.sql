-- Run separately under the migration identity. No bootstrap DDL on startup.
CREATE TABLE ai_mcp_connection (
    owner_key bytea PRIMARY KEY CHECK (octet_length(owner_key) = 32),
    generation text NOT NULL CHECK (length(generation) = 43),
    sealed bytea CHECK (sealed IS NULL OR octet_length(sealed) BETWEEN 29 AND 65536)
);

-- One versioned selection from the protected catalog. No URLs or credentials.
CREATE TABLE ai_mcp_registry (
    singleton boolean PRIMARY KEY CHECK (singleton),
    revision bigint NOT NULL DEFAULT 0 CHECK (revision >= 0),
    enabled jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(enabled) = 'object' AND octet_length(enabled::text) <= 8192),
    changed_by bytea CHECK (octet_length(changed_by) = 32),
    changed_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO ai_mcp_registry(singleton) VALUES (true);
