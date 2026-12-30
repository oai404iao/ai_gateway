ALTER TABLE upstream_credentials
    ADD COLUMN session_identity_mapping_enabled INTEGER NOT NULL DEFAULT 0 CHECK (session_identity_mapping_enabled IN (0,1));

CREATE TABLE credential_identity_mappings (
    credential_id TEXT NOT NULL REFERENCES upstream_credentials(id) ON DELETE CASCADE,
    identity_type TEXT NOT NULL CHECK (identity_type IN ('session', 'turn', 'context_window')),
    client_identity TEXT NOT NULL CHECK (length(client_identity) BETWEEN 1 AND 512 AND instr(client_identity, char(0))=0),
    gateway_identity TEXT NOT NULL CHECK (length(gateway_identity) BETWEEN 1 AND 128 AND instr(gateway_identity, char(0))=0),
    created_at TEXT NOT NULL DEFAULT (ag_now()) CHECK (ag_time_valid(created_at) AND instr(created_at, char(0))=0),
    PRIMARY KEY (credential_id, identity_type, client_identity),
    UNIQUE (credential_id, identity_type, gateway_identity)
) STRICT;
