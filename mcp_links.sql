-- Run separately under the migration identity. No bootstrap DDL on startup.
CREATE TABLE ai_mcp_connection (
    owner_key bytea PRIMARY KEY CHECK (octet_length(owner_key) = 32),
    generation text NOT NULL CHECK (length(generation) = 43),
    sealed bytea CHECK (sealed IS NULL OR octet_length(sealed) BETWEEN 29 AND 65536)
);
