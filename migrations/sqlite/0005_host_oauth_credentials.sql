CREATE TABLE upstream_credentials_new (
    id TEXT CONSTRAINT upstream_credentials_pkey PRIMARY KEY NOT NULL CHECK (ag_uuid_valid(id)),
    name TEXT NOT NULL CONSTRAINT upstream_credentials_name_check CHECK (length(trim(name)) BETWEEN 1 AND 100),
    kind TEXT NOT NULL CONSTRAINT upstream_credentials_kind_check CHECK (kind IN ('bearer','header','codex_oauth','host_oauth')),
    header_name TEXT,
    secret TEXT,
    allowed_base_urls TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(allowed_base_urls)),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    revision TEXT NOT NULL DEFAULT (ag_md5_uuid(hex(randomblob(32)))) CHECK (ag_uuid_valid(revision)),
    created_at TEXT NOT NULL DEFAULT (ag_now()) CHECK (ag_time_valid(created_at)),
    updated_at TEXT NOT NULL DEFAULT (ag_now()) CHECK (ag_time_valid(updated_at)),
    deleted_at TEXT CHECK (deleted_at IS NULL OR ag_time_valid(deleted_at)), connector_kind TEXT NOT NULL DEFAULT 'general' CONSTRAINT upstream_credentials_connector_kind_check CHECK (length(connector_kind) BETWEEN 1 AND 64 AND connector_kind GLOB '[a-z]*' AND connector_kind NOT GLOB '*[^a-z0-9_-]*' AND ((kind='codex_oauth')=(connector_kind='codex')) AND (kind<>'host_oauth' OR connector_kind<>'general')),
    UNIQUE (id, connector_kind),
    CONSTRAINT upstream_credentials_scope_check CHECK (json_type(allowed_base_urls)='array'),
    CONSTRAINT upstream_credentials_auth_check CHECK (
        (deleted_at IS NOT NULL AND secret IS NULL AND NOT enabled)
        OR (deleted_at IS NULL AND (
            (kind IN ('codex_oauth','host_oauth') AND secret IS NULL AND header_name IS NULL AND json_array_length(allowed_base_urls)>0
                AND (kind<>'host_oauth' OR json_array_length(allowed_base_urls)=1))
            OR (kind='bearer' AND secret IS NOT NULL AND length(trim(secret))>0
                AND header_name IS NULL AND json_array_length(allowed_base_urls)>0)
            OR (kind='header' AND secret IS NOT NULL AND length(trim(secret))>0
                AND header_name IS NOT NULL AND json_array_length(allowed_base_urls)>0)
        ))
    )
) STRICT;

CREATE TABLE codex_oauth_credentials_new (
    channel_id TEXT NOT NULL CONSTRAINT codex_oauth_credentials_channel_id_storage CHECK (channel_id IS NULL OR (ag_uuid_valid(channel_id))) CHECK (channel_id IS NULL OR instr(channel_id, char(0))=0),
    label TEXT NOT NULL CONSTRAINT codex_oauth_credentials_label_storage CHECK (label IS NULL OR (length(label) <= 100)) CHECK (label IS NULL OR instr(label, char(0))=0),
    email TEXT CONSTRAINT codex_oauth_credentials_email_storage CHECK (email IS NULL OR (length(email) <= 320)) CHECK (email IS NULL OR instr(email, char(0))=0),
    account_id TEXT CONSTRAINT codex_oauth_credentials_account_id_storage CHECK (account_id IS NULL OR (length(account_id) <= 300)) CHECK (account_id IS NULL OR instr(account_id, char(0))=0),
    plan_type TEXT CONSTRAINT codex_oauth_credentials_plan_type_storage CHECK (plan_type IS NULL OR (length(plan_type) <= 100)) CHECK (plan_type IS NULL OR instr(plan_type, char(0))=0),
    is_fedramp INTEGER DEFAULT (0) NOT NULL CONSTRAINT codex_oauth_credentials_is_fedramp_storage CHECK (is_fedramp IS NULL OR (is_fedramp IN (0,1))),
    id_token TEXT NOT NULL CHECK (id_token IS NULL OR instr(id_token, char(0))=0),
    access_token TEXT NOT NULL CHECK (access_token IS NULL OR instr(access_token, char(0))=0),
    refresh_token TEXT NOT NULL CHECK (refresh_token IS NULL OR instr(refresh_token, char(0))=0),
    access_token_expires_at TEXT CONSTRAINT codex_oauth_credentials_access_token_expires_at_storage CHECK (access_token_expires_at IS NULL OR (ag_time_valid(access_token_expires_at))) CHECK (access_token_expires_at IS NULL OR instr(access_token_expires_at, char(0))=0),
    last_refreshed_at TEXT NOT NULL CONSTRAINT codex_oauth_credentials_last_refreshed_at_storage CHECK (last_refreshed_at IS NULL OR (ag_time_valid(last_refreshed_at))) CHECK (last_refreshed_at IS NULL OR instr(last_refreshed_at, char(0))=0),
    refresh_generation INTEGER DEFAULT (0) NOT NULL,
    reauth_required INTEGER DEFAULT (0) NOT NULL CONSTRAINT codex_oauth_credentials_reauth_required_storage CHECK (reauth_required IS NULL OR (reauth_required IN (0,1))),
    enabled INTEGER DEFAULT (1) NOT NULL CONSTRAINT codex_oauth_credentials_enabled_storage CHECK (enabled IS NULL OR (enabled IN (0,1))),
    quota_threshold_percent INTEGER DEFAULT (95) NOT NULL CONSTRAINT codex_oauth_credentials_quota_threshold_percent_storage CHECK (quota_threshold_percent IS NULL OR (quota_threshold_percent BETWEEN -32768 AND 32767)),
    runtime_status TEXT DEFAULT ('active') NOT NULL CHECK (runtime_status IS NULL OR instr(runtime_status, char(0))=0),
    quota_allowed INTEGER CONSTRAINT codex_oauth_credentials_quota_allowed_storage CHECK (quota_allowed IS NULL OR (quota_allowed IN (0,1))),
    quota_limit_reached INTEGER CONSTRAINT codex_oauth_credentials_quota_limit_reached_storage CHECK (quota_limit_reached IS NULL OR (quota_limit_reached IN (0,1))),
    primary_used_percent INTEGER CONSTRAINT codex_oauth_credentials_primary_used_percent_storage CHECK (primary_used_percent IS NULL OR (primary_used_percent BETWEEN -2147483648 AND 2147483647)),
    primary_window_seconds INTEGER CONSTRAINT codex_oauth_credentials_primary_window_seconds_storage CHECK (primary_window_seconds IS NULL OR (primary_window_seconds BETWEEN -2147483648 AND 2147483647)),
    primary_reset_at TEXT CONSTRAINT codex_oauth_credentials_primary_reset_at_storage CHECK (primary_reset_at IS NULL OR (ag_time_valid(primary_reset_at))) CHECK (primary_reset_at IS NULL OR instr(primary_reset_at, char(0))=0),
    secondary_used_percent INTEGER CONSTRAINT codex_oauth_credentials_secondary_used_percent_storage CHECK (secondary_used_percent IS NULL OR (secondary_used_percent BETWEEN -2147483648 AND 2147483647)),
    secondary_window_seconds INTEGER CONSTRAINT codex_oauth_credentials_secondary_window_seconds_storage CHECK (secondary_window_seconds IS NULL OR (secondary_window_seconds BETWEEN -2147483648 AND 2147483647)),
    secondary_reset_at TEXT CONSTRAINT codex_oauth_credentials_secondary_reset_at_storage CHECK (secondary_reset_at IS NULL OR (ag_time_valid(secondary_reset_at))) CHECK (secondary_reset_at IS NULL OR instr(secondary_reset_at, char(0))=0),
    quota_checked_at TEXT CONSTRAINT codex_oauth_credentials_quota_checked_at_storage CHECK (quota_checked_at IS NULL OR (ag_time_valid(quota_checked_at))) CHECK (quota_checked_at IS NULL OR instr(quota_checked_at, char(0))=0),
    last_error_code TEXT CONSTRAINT codex_oauth_credentials_last_error_code_storage CHECK (last_error_code IS NULL OR (length(last_error_code) <= 100)) CHECK (last_error_code IS NULL OR instr(last_error_code, char(0))=0),
    last_error_summary TEXT CONSTRAINT codex_oauth_credentials_last_error_summary_storage CHECK (last_error_summary IS NULL OR (length(last_error_summary) <= 1000)) CHECK (last_error_summary IS NULL OR instr(last_error_summary, char(0))=0),
    created_at TEXT DEFAULT (ag_now()) NOT NULL CONSTRAINT codex_oauth_credentials_created_at_storage CHECK (created_at IS NULL OR (ag_time_valid(created_at))) CHECK (created_at IS NULL OR instr(created_at, char(0))=0),
    updated_at TEXT DEFAULT (ag_now()) NOT NULL CONSTRAINT codex_oauth_credentials_updated_at_storage CHECK (updated_at IS NULL OR (ag_time_valid(updated_at))) CHECK (updated_at IS NULL OR instr(updated_at, char(0))=0),
    user_id TEXT CONSTRAINT codex_oauth_credentials_user_id_storage CHECK (user_id IS NULL OR (length(user_id) <= 300)) CHECK (user_id IS NULL OR instr(user_id, char(0))=0),
    deleted_at TEXT CONSTRAINT codex_oauth_credentials_deleted_at_storage CHECK (deleted_at IS NULL OR (ag_time_valid(deleted_at))) CHECK (deleted_at IS NULL OR instr(deleted_at, char(0))=0),
    quota_reset_credits_available INTEGER, proxy_id TEXT
    REFERENCES proxies(id) ON DELETE RESTRICT CHECK(proxy_id IS NULL OR ag_uuid_valid(proxy_id)), available_models TEXT NOT NULL DEFAULT '[]'
    CHECK(json_valid(available_models) AND json_type(available_models)='array'),
    plugin_id TEXT NOT NULL DEFAULT 'codex' CHECK (plugin_id <> 'general'),
    CONSTRAINT codex_oauth_credentials_access_token_check CHECK ((length(access_token) > 0)),
    CONSTRAINT codex_oauth_credentials_account_id_check CHECK ((trim(account_id) <> '')),
    CONSTRAINT codex_oauth_credentials_account_or_user_check CHECK (plugin_id <> 'codex' OR account_id IS NOT NULL OR user_id IS NOT NULL),
    CONSTRAINT codex_oauth_credentials_check CHECK (((NOT reauth_required) OR ag_array_contains(json_array('unavailable', 'disabled'), runtime_status))),
    CONSTRAINT codex_oauth_credentials_id_token_check CHECK (plugin_id <> 'codex' OR length(id_token) > 0),
    CONSTRAINT codex_oauth_credentials_label_check CHECK ((trim(label) <> '')),
    CONSTRAINT codex_oauth_credentials_primary_used_percent_check CHECK (((primary_used_percent >= 0) AND (primary_used_percent <= 100))),
    CONSTRAINT codex_oauth_credentials_primary_window_seconds_check CHECK ((primary_window_seconds > 0)),
    CONSTRAINT codex_oauth_credentials_quota_threshold_percent_check CHECK (((quota_threshold_percent >= 1) AND (quota_threshold_percent <= 100))),
    CONSTRAINT codex_oauth_credentials_refresh_generation_check CHECK ((refresh_generation >= 0)),
    CONSTRAINT codex_oauth_credentials_refresh_token_check CHECK ((length(refresh_token) > 0)),
    CONSTRAINT codex_oauth_credentials_reset_credits_check CHECK (((quota_reset_credits_available IS NULL) OR (quota_reset_credits_available >= 0))),
    CONSTRAINT codex_oauth_credentials_runtime_status_check CHECK (ag_array_contains(json_array('active', 'draining', 'unavailable', 'disabled'), runtime_status)),
    CONSTRAINT codex_oauth_credentials_secondary_used_percent_check CHECK (((secondary_used_percent >= 0) AND (secondary_used_percent <= 100))),
    CONSTRAINT codex_oauth_credentials_secondary_window_seconds_check CHECK ((secondary_window_seconds > 0)),
    CONSTRAINT codex_oauth_credentials_user_id_check CHECK (((user_id IS NULL) OR (trim(user_id) <> ''))),
    CONSTRAINT codex_oauth_credentials_pkey PRIMARY KEY (channel_id),
    CONSTRAINT codex_oauth_credentials_channel_id_fkey FOREIGN KEY (channel_id, plugin_id) REFERENCES upstream_credentials (id, connector_kind) ON DELETE RESTRICT
) STRICT;

INSERT INTO upstream_credentials_new SELECT * FROM upstream_credentials;
INSERT INTO codex_oauth_credentials_new SELECT c.*, 'codex' FROM codex_oauth_credentials c;

DROP TABLE codex_oauth_credentials;
DROP TABLE upstream_credentials;
ALTER TABLE upstream_credentials_new RENAME TO upstream_credentials;
ALTER TABLE codex_oauth_credentials_new RENAME TO codex_oauth_credentials;

CREATE INDEX codex_credentials_account_identity_idx
    ON codex_oauth_credentials(plugin_id, account_id, user_id) WHERE deleted_at IS NULL;
CREATE INDEX codex_oauth_credentials_quota_idx ON codex_oauth_credentials (runtime_status, quota_checked_at);
CREATE INDEX codex_oauth_credentials_refresh_idx ON codex_oauth_credentials (runtime_status, access_token_expires_at);

CREATE TRIGGER canonical_credential_codex_operation_fence BEFORE UPDATE ON upstream_credentials
WHEN OLD.kind IN ('codex_oauth','host_oauth') AND EXISTS (
    SELECT 1 FROM _gateway_codex_operations WHERE credential_id=OLD.id
) BEGIN
    SELECT RAISE(ABORT, 'codex_operation_pending');
END;

CREATE TRIGGER codex_oauth_credentials_timestamp BEFORE UPDATE ON codex_oauth_credentials
WHEN NEW.updated_at IS NOT ag_now() BEGIN
    SELECT RAISE(ABORT, 'codex_oauth_credentials_timestamp');
END;

CREATE TRIGGER codex_operation_delete_fence BEFORE DELETE ON codex_oauth_credentials
WHEN EXISTS(SELECT 1 FROM _gateway_codex_operations WHERE credential_id=OLD.channel_id)
BEGIN SELECT RAISE(ABORT,'codex_operation_pending'); END;

CREATE TRIGGER codex_operation_update_fence BEFORE UPDATE ON codex_oauth_credentials
WHEN EXISTS(SELECT 1 FROM _gateway_codex_operations WHERE credential_id=OLD.channel_id)
BEGIN SELECT RAISE(ABORT,'codex_operation_pending'); END;

CREATE TRIGGER codex_token_revision AFTER UPDATE OF access_token ON codex_oauth_credentials
WHEN OLD.access_token IS NOT NEW.access_token AND NEW.deleted_at IS NULL
BEGIN
    UPDATE upstream_credentials SET revision=ag_md5_uuid(hex(randomblob(32))),updated_at=ag_now()
    WHERE id=NEW.channel_id;
END;

CREATE TRIGGER upstream_credentials_connector_guard BEFORE UPDATE ON upstream_credentials
WHEN NEW.connector_kind<>OLD.connector_kind
BEGIN SELECT RAISE(ABORT,'credential connector is immutable'); END;

CREATE TRIGGER upstream_credentials_lifecycle BEFORE UPDATE ON upstream_credentials
WHEN OLD.deleted_at IS NOT NULL OR NEW.id<>OLD.id OR NEW.kind<>OLD.kind
 OR (NEW.deleted_at IS NOT NULL AND EXISTS (
    SELECT 1 FROM upstream_channels WHERE credential_id=NEW.id AND deleted_at IS NULL
))
BEGIN SELECT RAISE(ABORT,'upstream_credentials_lifecycle'); END;

CREATE TRIGGER upstream_credentials_no_delete BEFORE DELETE ON upstream_credentials
BEGIN SELECT RAISE(ABORT,'upstream_credentials_lifecycle'); END;

ALTER TABLE codex_oauth_flows ADD COLUMN plugin_id TEXT NOT NULL DEFAULT 'codex'
    CHECK (length(plugin_id) BETWEEN 1 AND 64 AND plugin_id GLOB '[a-z]*'
           AND plugin_id NOT GLOB '*[^a-z0-9_-]*' AND plugin_id <> 'general');
