ALTER TABLE channel_capabilities
    ADD COLUMN responses_continuation TEXT NOT NULL DEFAULT 'off'
    CHECK (responses_continuation IN ('off', 'observe', 'auto'));

CREATE TABLE new_candidates (
    tier_id TEXT NOT NULL CONSTRAINT model_capability_candidates_tier_id_storage CHECK (tier_id IS NULL OR (ag_uuid_valid(tier_id) AND instr(tier_id, char(0))=0)),
    operation TEXT NOT NULL CONSTRAINT model_capability_candidates_operation_storage CHECK (operation IS NULL OR instr(operation, char(0))=0),
    capability_id TEXT NOT NULL CONSTRAINT model_capability_candidates_capability_id_storage CHECK (capability_id IS NULL OR (ag_uuid_valid(capability_id) AND instr(capability_id, char(0))=0)),
    upstream_model TEXT NOT NULL CONSTRAINT model_capability_candidates_upstream_model_storage CHECK (upstream_model IS NULL OR (length(upstream_model) <= 300 AND instr(upstream_model, char(0))=0)),
    weight INTEGER NOT NULL CONSTRAINT model_capability_candidates_weight_storage CHECK (weight IS NULL OR weight BETWEEN -2147483648 AND 2147483647),
    target_operation TEXT NOT NULL,
    CONSTRAINT model_capability_candidates_pkey PRIMARY KEY (tier_id, capability_id, upstream_model),
    CONSTRAINT model_capability_candidates_tier_fk
        FOREIGN KEY (tier_id, operation)
        REFERENCES model_capability_tiers (id, operation) ON DELETE CASCADE,
    CONSTRAINT model_capability_candidates_capability_fk
        FOREIGN KEY (capability_id, target_operation)
        REFERENCES channel_capabilities (id, operation) ON DELETE RESTRICT,
    CONSTRAINT model_capability_candidates_upstream_model_check
        CHECK (trim(upstream_model) <> ''),
    CONSTRAINT model_capability_candidates_weight_check
        CHECK (weight > 0)
) STRICT;

INSERT INTO new_candidates(tier_id,operation,capability_id,upstream_model,weight,target_operation)
SELECT tier_id,operation,capability_id,upstream_model,weight,operation FROM model_capability_candidates;
DROP TABLE model_capability_candidates;
ALTER TABLE new_candidates RENAME TO model_capability_candidates;
CREATE INDEX model_capability_candidates_capability_id_idx ON model_capability_candidates(capability_id);

ALTER TABLE request_logs ADD COLUMN target_operation TEXT;
ALTER TABLE request_logs ADD COLUMN dispatch TEXT;
