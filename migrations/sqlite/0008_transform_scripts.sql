CREATE TABLE transform_scripts (
    id TEXT PRIMARY KEY CHECK (ag_uuid_valid(id)),
    name TEXT NOT NULL,
    sdk_version INTEGER NOT NULL,
    source TEXT NOT NULL,
    active_version INTEGER,
    updated_at TEXT NOT NULL CHECK (ag_time_valid(updated_at)),
    FOREIGN KEY (id, active_version) REFERENCES transform_script_versions(script_id, version)
) STRICT;

CREATE TABLE transform_script_versions (
    script_id TEXT NOT NULL REFERENCES transform_scripts(id),
    version INTEGER NOT NULL CHECK (version > 0),
    sdk_version INTEGER NOT NULL,
    source TEXT NOT NULL,
    hooks TEXT NOT NULL CHECK (ag_json_valid(hooks) AND json_type(hooks) = 'array'),
    config_schema TEXT NOT NULL CHECK (ag_json_valid(config_schema) AND json_type(config_schema) = 'object'),
    digest TEXT NOT NULL,
    published_by TEXT NOT NULL REFERENCES users(id),
    published_at TEXT NOT NULL CHECK (ag_time_valid(published_at)),
    PRIMARY KEY (script_id, version)
) STRICT;

CREATE TABLE capability_scripts (
    capability_id TEXT NOT NULL REFERENCES channel_capabilities(id),
    position INTEGER NOT NULL CHECK (position >= 0),
    script_id TEXT NOT NULL REFERENCES transform_scripts(id),
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    config TEXT NOT NULL CHECK (ag_json_valid(config) AND json_type(config) = 'object'),
    PRIMARY KEY (capability_id, position)
) STRICT;
CREATE INDEX capability_scripts_script_idx ON capability_scripts(script_id);
