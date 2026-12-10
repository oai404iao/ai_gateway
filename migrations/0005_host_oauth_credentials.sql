ALTER TABLE upstream_credentials
    DROP CONSTRAINT upstream_credentials_kind_check,
    DROP CONSTRAINT upstream_credentials_connector_kind_check,
    DROP CONSTRAINT upstream_credentials_auth_check,
    ADD CONSTRAINT upstream_credentials_kind_check
        CHECK (kind IN ('bearer', 'header', 'codex_oauth', 'host_oauth')),
    ADD CONSTRAINT upstream_credentials_connector_kind_check
        CHECK (connector_kind ~ '^[a-z][a-z0-9_-]{0,63}$'
               AND ((kind = 'codex_oauth') = (connector_kind = 'codex'))
               AND (kind <> 'host_oauth' OR connector_kind <> 'general')),
    ADD CONSTRAINT upstream_credentials_auth_check
        CHECK ((deleted_at IS NOT NULL AND secret IS NULL AND NOT enabled)
            OR (deleted_at IS NULL AND jsonb_array_length(allowed_base_urls) > 0 AND (
                (kind IN ('codex_oauth', 'host_oauth') AND secret IS NULL AND header_name IS NULL
                    AND (kind <> 'host_oauth' OR jsonb_array_length(allowed_base_urls) = 1))
                OR (kind = 'bearer' AND secret IS NOT NULL AND length(btrim(secret)) > 0 AND header_name IS NULL)
                OR (kind = 'header' AND secret IS NOT NULL AND length(btrim(secret)) > 0 AND header_name IS NOT NULL)
            ))),
    ADD UNIQUE (id, connector_kind);

ALTER TABLE codex_oauth_credentials
    ADD COLUMN plugin_id text NOT NULL DEFAULT 'codex' CHECK (plugin_id <> 'general'),
    DROP CONSTRAINT codex_oauth_credentials_channel_id_fkey,
    DROP CONSTRAINT codex_oauth_credentials_account_or_user_check,
    DROP CONSTRAINT codex_oauth_credentials_id_token_check,
    ADD CONSTRAINT codex_oauth_credentials_channel_id_fkey FOREIGN KEY (channel_id, plugin_id)
        REFERENCES upstream_credentials (id, connector_kind) ON DELETE RESTRICT,
    ADD CONSTRAINT codex_oauth_credentials_account_or_user_check
        CHECK (plugin_id <> 'codex' OR account_id IS NOT NULL OR user_id IS NOT NULL),
    ADD CONSTRAINT codex_oauth_credentials_id_token_check
        CHECK (plugin_id <> 'codex' OR length(id_token) > 0);

DROP INDEX codex_credentials_account_identity_idx;
CREATE INDEX codex_credentials_account_identity_idx
    ON codex_oauth_credentials (plugin_id, account_id, user_id) WHERE deleted_at IS NULL;

ALTER TABLE codex_oauth_flows
    ADD COLUMN plugin_id text NOT NULL DEFAULT 'codex'
        CHECK (plugin_id ~ '^[a-z][a-z0-9_-]{0,63}$' AND plugin_id <> 'general');
