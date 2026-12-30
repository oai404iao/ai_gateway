DROP TRIGGER IF EXISTS models_tombstone;
DROP TRIGGER IF EXISTS request_settlements_validate;

CREATE TABLE "channel_capabilities_new" (
    id TEXT NOT NULL CONSTRAINT channel_capabilities_id_storage CHECK (id IS NULL OR (ag_uuid_valid(id) AND instr(id, char(0))=0)),
    channel_id TEXT NOT NULL CONSTRAINT channel_capabilities_channel_id_storage CHECK (channel_id IS NULL OR (ag_uuid_valid(channel_id) AND instr(channel_id, char(0))=0)),
    operation TEXT NOT NULL CONSTRAINT channel_capabilities_operation_storage CHECK (operation IS NULL OR instr(operation, char(0))=0),
    enabled INTEGER DEFAULT 0 NOT NULL CONSTRAINT channel_capabilities_enabled_storage CHECK (enabled IS NULL OR enabled IN (0,1)),
    available_models TEXT DEFAULT '[]' NOT NULL CONSTRAINT channel_capabilities_available_models_storage CHECK (available_models IS NULL OR (ag_array_valid(available_models, 'text') AND instr(available_models, char(0))=0)),
    request_compression TEXT DEFAULT 'default' NOT NULL CONSTRAINT channel_capabilities_request_compression_storage CHECK (request_compression IS NULL OR instr(request_compression, char(0))=0),
    test_model TEXT CONSTRAINT channel_capabilities_test_model_storage CHECK (test_model IS NULL OR (length(test_model) <= 300 AND instr(test_model, char(0))=0)),
    test_pricing_model_id TEXT CONSTRAINT channel_capabilities_test_pricing_model_id_storage CHECK (test_pricing_model_id IS NULL OR (ag_uuid_valid(test_pricing_model_id) AND instr(test_pricing_model_id, char(0))=0)),
    auto_disabled INTEGER DEFAULT 0 NOT NULL CONSTRAINT channel_capabilities_auto_disabled_storage CHECK (auto_disabled IS NULL OR auto_disabled IN (0,1)),
    auto_disable_reason TEXT CONSTRAINT channel_capabilities_auto_disable_reason_storage CHECK (auto_disable_reason IS NULL OR (length(auto_disable_reason) <= 500 AND instr(auto_disable_reason, char(0))=0)),
    auto_disable_at TEXT CONSTRAINT channel_capabilities_auto_disable_at_storage CHECK (auto_disable_at IS NULL OR (ag_time_valid(auto_disable_at) AND instr(auto_disable_at, char(0))=0)),
    auto_disable_allowed INTEGER DEFAULT 0 NOT NULL CONSTRAINT channel_capabilities_auto_disable_allowed_storage CHECK (auto_disable_allowed IS NULL OR auto_disable_allowed IN (0,1)),
    status_statistics_enabled INTEGER DEFAULT 0 NOT NULL CONSTRAINT channel_capabilities_status_statistics_enabled_storage CHECK (status_statistics_enabled IS NULL OR status_statistics_enabled IN (0,1)),
    config_template_id TEXT CONSTRAINT channel_capabilities_config_template_id_storage CHECK (config_template_id IS NULL OR (ag_uuid_valid(config_template_id) AND instr(config_template_id, char(0))=0)),
    override_document TEXT DEFAULT '{}' NOT NULL CONSTRAINT channel_capabilities_override_document_storage CHECK (override_document IS NULL OR (ag_json_valid(override_document) AND instr(override_document, char(0))=0)),
    billing_multiplier TEXT DEFAULT '1' NOT NULL CONSTRAINT channel_capabilities_billing_multiplier_storage CHECK (billing_multiplier IS NULL OR (ag_decimal_valid(billing_multiplier, 24, 12) AND instr(billing_multiplier, char(0))=0)),
    revision TEXT NOT NULL DEFAULT (ag_md5_uuid(hex(randomblob(32)))) CONSTRAINT channel_capabilities_revision_storage CHECK (revision IS NULL OR (ag_uuid_valid(revision) AND instr(revision, char(0))=0)),
    created_at TEXT DEFAULT (ag_now()) NOT NULL CONSTRAINT channel_capabilities_created_at_storage CHECK (created_at IS NULL OR (ag_time_valid(created_at) AND instr(created_at, char(0))=0)),
    updated_at TEXT DEFAULT (ag_now()) NOT NULL CONSTRAINT channel_capabilities_updated_at_storage CHECK (updated_at IS NULL OR (ag_time_valid(updated_at) AND instr(updated_at, char(0))=0)),
    deleted_at TEXT CONSTRAINT channel_capabilities_deleted_at_storage CHECK (deleted_at IS NULL OR (ag_time_valid(deleted_at) AND instr(deleted_at, char(0))=0)),
    CONSTRAINT channel_capabilities_channel_operation_key UNIQUE (channel_id, operation),
    CONSTRAINT channel_capabilities_id_operation_key UNIQUE (id, operation),
    CONSTRAINT channel_capabilities_operation_check CHECK (operation IN ('chat_completion','responses','responses-ws','web_search','images_edit','images_generation','anthropic_messages','gemini_generate_content')),
    CONSTRAINT channel_capabilities_available_models_check CHECK (ag_array_position(available_models, NULL) IS NULL),
    CONSTRAINT channel_capabilities_request_compression_check CHECK (ag_array_contains(json_array('default', 'zstd'), request_compression)),
    CONSTRAINT channel_capabilities_request_compression_operation_check CHECK (request_compression='default' OR operation='responses'),
    CONSTRAINT channel_capabilities_override_document_check CHECK (json_type(override_document) = 'object'),
    CONSTRAINT channel_capabilities_billing_multiplier_check CHECK (ag_decimal_cmp(billing_multiplier, '0') >= 0),
    CONSTRAINT channel_capabilities_test_model_pair_check CHECK ((test_model IS NULL) = (test_pricing_model_id IS NULL)),
    CONSTRAINT channel_capabilities_test_model_catalogue_check CHECK (test_model IS NULL OR ag_array_contains(available_models, test_model)),
    CONSTRAINT channel_capabilities_probe_check CHECK (test_model IS NULL OR operation IN ('chat_completion','responses','anthropic_messages','gemini_generate_content')),
    CONSTRAINT channel_capabilities_auto_disable_check CHECK (auto_disabled OR (auto_disable_reason IS NULL AND auto_disable_at IS NULL)),
    CONSTRAINT channel_capabilities_deleted_state_check CHECK (deleted_at IS NULL OR (NOT enabled AND NOT auto_disabled)),
    CONSTRAINT channel_capabilities_pkey PRIMARY KEY (id),
    CONSTRAINT channel_capabilities_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES upstream_channels (id) ON DELETE RESTRICT,
    CONSTRAINT channel_capabilities_test_pricing_model_id_fkey FOREIGN KEY (test_pricing_model_id) REFERENCES models (id) ON DELETE RESTRICT,
    CONSTRAINT channel_capabilities_config_template_id_fkey FOREIGN KEY (config_template_id) REFERENCES config_templates (id) ON DELETE RESTRICT
) STRICT;

INSERT INTO channel_capabilities_new SELECT * FROM channel_capabilities;
DROP TABLE channel_capabilities;
ALTER TABLE channel_capabilities_new RENAME TO channel_capabilities;

CREATE INDEX channel_capabilities_deleted_at_idx ON channel_capabilities (deleted_at) WHERE deleted_at IS NOT NULL;
CREATE TRIGGER capabilities_active_probe_insert BEFORE INSERT ON channel_capabilities
WHEN EXISTS (SELECT 1 FROM models WHERE id=NEW.test_pricing_model_id AND deleted_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT,'capabilities_active_probe');
END;
CREATE TRIGGER capabilities_active_probe_update BEFORE UPDATE OF test_pricing_model_id ON channel_capabilities
WHEN EXISTS (SELECT 1 FROM models WHERE id=NEW.test_pricing_model_id AND deleted_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT,'capabilities_active_probe');
END;
CREATE TRIGGER channel_capabilities_preserve_tombstones_delete BEFORE DELETE ON channel_capabilities BEGIN
    SELECT RAISE(ABORT, 'channel_capabilities_preserve_tombstones');
END;
CREATE TRIGGER channel_capabilities_preserve_tombstones_update BEFORE UPDATE ON channel_capabilities
WHEN OLD.deleted_at IS NOT NULL BEGIN
    SELECT RAISE(ABORT, 'channel_capabilities_preserve_tombstones');
END;
CREATE TRIGGER channel_capabilities_timestamp BEFORE UPDATE ON channel_capabilities
WHEN NEW.updated_at IS NOT ag_now() BEGIN
    SELECT RAISE(ABORT, 'channel_capabilities_timestamp');
END;

CREATE TABLE "model_operation_rules_new" (
    id TEXT NOT NULL CONSTRAINT model_operation_rules_id_storage CHECK (id IS NULL OR (ag_uuid_valid(id) AND instr(id, char(0))=0)),
    model_routing_profile_id TEXT NOT NULL CONSTRAINT model_operation_rules_model_routing_profile_id_storage CHECK (model_routing_profile_id IS NULL OR (ag_uuid_valid(model_routing_profile_id) AND instr(model_routing_profile_id, char(0))=0)),
    operation TEXT NOT NULL CONSTRAINT model_operation_rules_operation_storage CHECK (operation IS NULL OR instr(operation, char(0))=0),
    enabled INTEGER DEFAULT 1 NOT NULL CONSTRAINT model_operation_rules_enabled_storage CHECK (enabled IS NULL OR enabled IN (0,1)),
    created_at TEXT DEFAULT (ag_now()) NOT NULL CONSTRAINT model_operation_rules_created_at_storage CHECK (created_at IS NULL OR (ag_time_valid(created_at) AND instr(created_at, char(0))=0)),
    updated_at TEXT DEFAULT (ag_now()) NOT NULL CONSTRAINT model_operation_rules_updated_at_storage CHECK (updated_at IS NULL OR (ag_time_valid(updated_at) AND instr(updated_at, char(0))=0)),
    CONSTRAINT model_operation_rules_profile_operation_key UNIQUE (model_routing_profile_id, operation),
    CONSTRAINT model_operation_rules_id_operation_key UNIQUE (id, operation),
    CONSTRAINT model_operation_rules_operation_check CHECK (operation IN ('chat_completion','responses','responses-ws','web_search','images_edit','images_generation','anthropic_messages','gemini_generate_content')),
    CONSTRAINT model_operation_rules_pkey PRIMARY KEY (id),
    CONSTRAINT model_operation_rules_model_routing_profile_id_fkey FOREIGN KEY (model_routing_profile_id) REFERENCES model_routing_profiles (id) ON DELETE CASCADE
) STRICT;

INSERT INTO model_operation_rules_new SELECT * FROM model_operation_rules;
DROP TABLE model_operation_rules;
ALTER TABLE model_operation_rules_new RENAME TO model_operation_rules;

CREATE TRIGGER model_operation_rules_timestamp BEFORE UPDATE ON model_operation_rules
WHEN NEW.updated_at IS NOT ag_now() BEGIN
    SELECT RAISE(ABORT, 'model_operation_rules_timestamp');
END;
CREATE TRIGGER operation_rules_active_model_insert BEFORE INSERT ON model_operation_rules
WHEN EXISTS (SELECT 1 FROM model_routing_profiles p JOIN models m ON m.id=p.model_id
             WHERE p.id=NEW.model_routing_profile_id AND m.deleted_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT,'operation_rules_active_model');
END;
CREATE TRIGGER operation_rules_active_model_update BEFORE UPDATE ON model_operation_rules
WHEN EXISTS (SELECT 1 FROM model_routing_profiles p JOIN models m ON m.id=p.model_id
             WHERE p.id=NEW.model_routing_profile_id AND m.deleted_at IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT,'operation_rules_active_model');
END;

CREATE TABLE "request_logs_new" (
    id TEXT NOT NULL CONSTRAINT request_logs_id_storage CHECK (id IS NULL OR (ag_uuid_valid(id))) CHECK (id IS NULL OR instr(id, char(0))=0),
    started_at TEXT NOT NULL CONSTRAINT request_logs_started_at_storage CHECK (started_at IS NULL OR (ag_time_valid(started_at))) CHECK (started_at IS NULL OR instr(started_at, char(0))=0),
    completed_at TEXT NOT NULL CONSTRAINT request_logs_completed_at_storage CHECK (completed_at IS NULL OR (ag_time_valid(completed_at))) CHECK (completed_at IS NULL OR instr(completed_at, char(0))=0),
    user_id TEXT NOT NULL CONSTRAINT request_logs_user_id_storage CHECK (user_id IS NULL OR (ag_uuid_valid(user_id))) CHECK (user_id IS NULL OR instr(user_id, char(0))=0),
    api_key_id TEXT NOT NULL CONSTRAINT request_logs_api_key_id_storage CHECK (api_key_id IS NULL OR (ag_uuid_valid(api_key_id))) CHECK (api_key_id IS NULL OR instr(api_key_id, char(0))=0),
    api_format TEXT COLLATE ag_api_format NOT NULL CONSTRAINT request_logs_api_format_storage CHECK (api_format IS NULL OR (api_format IN ('open_ai_chat_completions','open_ai_responses','open_ai_images','anthropic_messages','gemini_generate_content'))) CHECK (api_format IS NULL OR instr(api_format, char(0))=0),
    client_model TEXT NOT NULL CONSTRAINT request_logs_client_model_storage CHECK (client_model IS NULL OR (length(client_model) <= 300)) CHECK (client_model IS NULL OR instr(client_model, char(0))=0),
    upstream_model TEXT CONSTRAINT request_logs_upstream_model_storage CHECK (upstream_model IS NULL OR (length(upstream_model) <= 300)) CHECK (upstream_model IS NULL OR instr(upstream_model, char(0))=0),
    model_rule_id TEXT CONSTRAINT request_logs_model_rule_id_storage CHECK (model_rule_id IS NULL OR (ag_uuid_valid(model_rule_id))) CHECK (model_rule_id IS NULL OR instr(model_rule_id, char(0))=0),
    channel_group_id TEXT CONSTRAINT request_logs_channel_group_id_storage CHECK (channel_group_id IS NULL OR (ag_uuid_valid(channel_group_id))) CHECK (channel_group_id IS NULL OR instr(channel_group_id, char(0))=0),
    channel_id TEXT CONSTRAINT request_logs_channel_id_storage CHECK (channel_id IS NULL OR (ag_uuid_valid(channel_id))) CHECK (channel_id IS NULL OR instr(channel_id, char(0))=0),
    outcome TEXT NOT NULL CHECK (outcome IS NULL OR instr(outcome, char(0))=0),
    response_status_code INTEGER CONSTRAINT request_logs_response_status_code_storage CHECK (response_status_code IS NULL OR (response_status_code BETWEEN -32768 AND 32767)),
    ttft_ms INTEGER CONSTRAINT request_logs_ttft_ms_storage CHECK (ttft_ms IS NULL OR (ttft_ms BETWEEN -2147483648 AND 2147483647)),
    total_duration_ms INTEGER CONSTRAINT request_logs_total_duration_ms_storage CHECK (total_duration_ms IS NULL OR (total_duration_ms BETWEEN -2147483648 AND 2147483647)),
    output_tokens_per_second TEXT CONSTRAINT request_logs_output_tokens_per_second_storage CHECK (output_tokens_per_second IS NULL OR (ag_decimal_valid(output_tokens_per_second, 14, 4))) CHECK (output_tokens_per_second IS NULL OR instr(output_tokens_per_second, char(0))=0),
    input_tokens INTEGER,
    cached_input_tokens INTEGER,
    cache_write_tokens INTEGER,
    output_tokens INTEGER,
    model_id TEXT CONSTRAINT request_logs_model_id_storage CHECK (model_id IS NULL OR (ag_uuid_valid(model_id))) CHECK (model_id IS NULL OR instr(model_id, char(0))=0),
    currency TEXT CONSTRAINT request_logs_currency_storage CHECK (currency IS NULL OR (length(currency) <= 3)) CHECK (currency IS NULL OR instr(currency, char(0))=0),
    price_unit_tokens INTEGER,
    price_effective_at TEXT CONSTRAINT request_logs_price_effective_at_storage CHECK (price_effective_at IS NULL OR (ag_time_valid(price_effective_at))) CHECK (price_effective_at IS NULL OR instr(price_effective_at, char(0))=0),
    input_unit_price TEXT CONSTRAINT request_logs_input_unit_price_storage CHECK (input_unit_price IS NULL OR (ag_decimal_valid(input_unit_price, 24, 12))) CHECK (input_unit_price IS NULL OR instr(input_unit_price, char(0))=0),
    cached_input_unit_price TEXT CONSTRAINT request_logs_cached_input_unit_price_storage CHECK (cached_input_unit_price IS NULL OR (ag_decimal_valid(cached_input_unit_price, 24, 12))) CHECK (cached_input_unit_price IS NULL OR instr(cached_input_unit_price, char(0))=0),
    cache_write_unit_price TEXT CONSTRAINT request_logs_cache_write_unit_price_storage CHECK (cache_write_unit_price IS NULL OR (ag_decimal_valid(cache_write_unit_price, 24, 12))) CHECK (cache_write_unit_price IS NULL OR instr(cache_write_unit_price, char(0))=0),
    output_unit_price TEXT CONSTRAINT request_logs_output_unit_price_storage CHECK (output_unit_price IS NULL OR (ag_decimal_valid(output_unit_price, 24, 12))) CHECK (output_unit_price IS NULL OR instr(output_unit_price, char(0))=0),
    cost_amount TEXT CONSTRAINT request_logs_cost_amount_storage CHECK (cost_amount IS NULL OR (ag_decimal_valid(cost_amount, 24, 8))) CHECK (cost_amount IS NULL OR instr(cost_amount, char(0))=0),
    error_code TEXT CONSTRAINT request_logs_error_code_storage CHECK (error_code IS NULL OR (length(error_code) <= 100)) CHECK (error_code IS NULL OR instr(error_code, char(0))=0),
    error_summary TEXT CONSTRAINT request_logs_error_summary_storage CHECK (error_summary IS NULL OR (length(error_summary) <= 16384)) CHECK (error_summary IS NULL OR instr(error_summary, char(0))=0),
    request_source TEXT DEFAULT ('client') NOT NULL CHECK (request_source IS NULL OR instr(request_source, char(0))=0),
    request_protocol TEXT DEFAULT ('non_stream') NOT NULL CHECK (request_protocol IS NULL OR instr(request_protocol, char(0))=0),
    reasoning_tokens INTEGER,
    reasoning_effort TEXT CONSTRAINT request_logs_reasoning_effort_storage CHECK (reasoning_effort IS NULL OR (length(reasoning_effort) <= 32)) CHECK (reasoning_effort IS NULL OR instr(reasoning_effort, char(0))=0),
    api_operation TEXT NOT NULL CHECK (api_operation IS NULL OR instr(api_operation, char(0))=0),
    peak_pricing INTEGER DEFAULT (0) NOT NULL CONSTRAINT request_logs_peak_pricing_storage CHECK (peak_pricing IS NULL OR (peak_pricing IN (0,1))),
    requested_service_tier TEXT CONSTRAINT request_logs_requested_service_tier_storage CHECK (requested_service_tier IS NULL OR (length(requested_service_tier) <= 32)) CHECK (requested_service_tier IS NULL OR instr(requested_service_tier, char(0))=0),
    service_tier TEXT CONSTRAINT request_logs_service_tier_storage CHECK (service_tier IS NULL OR (length(service_tier) <= 32)) CHECK (service_tier IS NULL OR instr(service_tier, char(0))=0),
    response_model TEXT CONSTRAINT request_logs_response_model_storage CHECK (response_model IS NULL OR (length(response_model) <= 300 AND instr(response_model, char(0))=0)),
    upstream_credential_id TEXT,
    provider_kind TEXT,
    allow_extra_credits INTEGER CHECK (allow_extra_credits IN (0,1)),
    expected_funding_source TEXT,
    actual_funding_source TEXT,
    credits_cost TEXT,
    credits_unit TEXT,
    upstream_outcome TEXT CHECK (upstream_outcome IN ('not_started','completed','interrupted','failed','incomplete','unknown')),
    delivery_outcome TEXT CHECK (delivery_outcome IN ('not_committed','delivered','disconnected','write_failed','transform_failed')),
    usage_state TEXT CHECK (usage_state IN ('final','partial','missing','invalid')),
    upstream_status_code INTEGER CHECK (upstream_status_code BETWEEN 100 AND 599),
    calculated_amount TEXT CHECK (calculated_amount IS NULL OR (ag_decimal_valid(calculated_amount,24,8) AND ag_decimal_cmp(calculated_amount,'0') >= 0)),
    client_kind TEXT,
    session_source TEXT,
    session_id TEXT,
    billing_mode TEXT CHECK (billing_mode IS NULL OR billing_mode IN ('token', 'per_image', 'per_second', 'per_request')),
    flat_unit_price TEXT CHECK (flat_unit_price IS NULL OR (ag_decimal_valid(flat_unit_price, 24, 12) AND ag_decimal_cmp(flat_unit_price, '0') >= 0 AND instr(flat_unit_price, char(0))=0)),
    billable_units TEXT CHECK (billable_units IS NULL OR (ag_decimal_valid(billable_units, 24, 6) AND ag_decimal_cmp(billable_units, '0') >= 0 AND instr(billable_units, char(0))=0)),
    CONSTRAINT request_logs_api_operation_format_check CHECK (
        (api_format='open_ai_chat_completions' AND api_operation='chat_completion')
        OR (api_format='open_ai_responses' AND api_operation IN ('responses','responses-ws','web_search'))
        OR (api_format='open_ai_images' AND api_operation IN ('images_generation','images_edit'))
        OR (api_format='anthropic_messages' AND api_operation='anthropic_messages')
        OR (api_format='gemini_generate_content' AND api_operation='gemini_generate_content')
    ),
    CONSTRAINT request_logs_cache_write_tokens_check CHECK ((cache_write_tokens >= 0)),
    CONSTRAINT request_logs_cache_write_unit_price_check CHECK ((ag_decimal_cmp(cache_write_unit_price, '0') >= 0)),
    CONSTRAINT request_logs_cached_input_tokens_check CHECK ((cached_input_tokens >= 0)),
    CONSTRAINT request_logs_cached_input_unit_price_check CHECK ((ag_decimal_cmp(cached_input_unit_price, '0') >= 0)),
    CONSTRAINT request_logs_check CHECK ((completed_at >= started_at)),
    CONSTRAINT request_logs_check1 CHECK (((cached_input_tokens IS NULL) OR ((input_tokens IS NOT NULL) AND (cached_input_tokens <= input_tokens)))),
    CONSTRAINT request_logs_check2 CHECK (((cache_write_tokens IS NULL) OR ((input_tokens IS NOT NULL) AND (cache_write_tokens <= input_tokens)))),
    CONSTRAINT request_logs_check3 CHECK ((((currency IS NULL) AND (price_unit_tokens IS NULL) AND (price_effective_at IS NULL) AND (input_unit_price IS NULL) AND (cached_input_unit_price IS NULL) AND (cache_write_unit_price IS NULL) AND (output_unit_price IS NULL)) OR ((currency IS NOT NULL) AND (price_unit_tokens IS NOT NULL) AND (price_effective_at IS NOT NULL) AND (input_unit_price IS NOT NULL) AND (cached_input_unit_price IS NOT NULL) AND (cache_write_unit_price IS NOT NULL) AND (output_unit_price IS NOT NULL)))),
    CONSTRAINT request_logs_cost_amount_check CHECK ((ag_decimal_cmp(cost_amount, '0') >= 0)),
    CONSTRAINT request_logs_currency_usd_only CHECK (((currency IS NULL) OR (currency = 'USD'))),
    CONSTRAINT request_logs_failed_cancelled_zero_cost_check CHECK (((NOT ag_array_contains(json_array('failed', 'cancelled'), outcome)) OR ((cost_amount IS NOT NULL) AND (ag_decimal_cmp(cost_amount, '0') = 0)))),
    CONSTRAINT request_logs_input_tokens_check CHECK ((input_tokens >= 0)),
    CONSTRAINT request_logs_input_unit_price_check CHECK ((ag_decimal_cmp(input_unit_price, '0') >= 0)),
    CONSTRAINT request_logs_outcome_check CHECK (ag_array_contains(json_array('succeeded', 'failed', 'rejected', 'cancelled'), outcome)),
    CONSTRAINT request_logs_output_tokens_check CHECK ((output_tokens >= 0)),
    CONSTRAINT request_logs_output_tokens_per_second_check CHECK ((ag_decimal_cmp(output_tokens_per_second, '0') >= 0)),
    CONSTRAINT request_logs_output_unit_price_check CHECK ((ag_decimal_cmp(output_unit_price, '0') >= 0)),
    CONSTRAINT request_logs_price_unit_tokens_check CHECK ((price_unit_tokens > 0)),
    CONSTRAINT request_logs_reasoning_tokens_check CHECK ((reasoning_tokens >= 0)),
    CONSTRAINT request_logs_reasoning_tokens_within_output CHECK (((reasoning_tokens IS NULL) OR ((output_tokens IS NOT NULL) AND (reasoning_tokens <= output_tokens)))),
    CONSTRAINT request_logs_request_protocol_check CHECK (ag_array_contains(json_array('non_stream', 'sse', 'websocket'), request_protocol)),
    CONSTRAINT request_logs_request_source_check CHECK (ag_array_contains(json_array('client', 'scheduled_test'), request_source)),
    CONSTRAINT request_logs_response_status_code_check CHECK (((response_status_code >= 100) AND (response_status_code <= 599))),
    CONSTRAINT request_logs_total_duration_ms_check CHECK ((total_duration_ms >= 0)),
    CONSTRAINT request_logs_ttft_ms_check CHECK ((ttft_ms >= 0)),
    CONSTRAINT request_logs_pkey PRIMARY KEY (id),
    CONSTRAINT request_logs_api_key_id_fkey FOREIGN KEY (api_key_id) REFERENCES api_keys (id) ON DELETE RESTRICT,
    CONSTRAINT request_logs_channel_group_id_fkey FOREIGN KEY (channel_group_id) REFERENCES group_identity_registry (id) ON DELETE RESTRICT,
    CONSTRAINT request_logs_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES channel_identity_registry (id) ON DELETE RESTRICT,
    CONSTRAINT request_logs_model_id_fkey FOREIGN KEY (model_id) REFERENCES models (id) ON DELETE RESTRICT,
    CONSTRAINT request_logs_model_rule_id_fkey FOREIGN KEY (model_rule_id) REFERENCES model_rule_identity_registry (id) ON DELETE RESTRICT,
    CONSTRAINT request_logs_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT
) STRICT;

INSERT INTO request_logs_new SELECT * FROM request_logs;
DROP TABLE request_logs;
ALTER TABLE request_logs_new RENAME TO request_logs;

CREATE INDEX request_logs_api_format_started_at_idx ON request_logs (api_format, started_at DESC, id DESC);
CREATE INDEX request_logs_api_key_id_started_at_idx ON request_logs (api_key_id, started_at DESC);
CREATE INDEX request_logs_channel_group_model_started_at_idx ON request_logs (channel_group_id, upstream_model, started_at DESC) WHERE (channel_group_id IS NOT NULL);
CREATE INDEX request_logs_channel_id_started_at_idx ON request_logs (channel_id, started_at DESC);
CREATE INDEX request_logs_channel_model_started_at_idx ON request_logs (channel_id, upstream_model, started_at DESC) WHERE (channel_id IS NOT NULL);
CREATE INDEX request_logs_client_model_started_at_idx ON request_logs (client_model, started_at DESC, id DESC);
CREATE INDEX request_logs_failed_started_at_idx ON request_logs (started_at DESC) WHERE (outcome = 'failed');
CREATE INDEX request_logs_outcome_started_at_idx ON request_logs (outcome, started_at DESC, id DESC);
CREATE INDEX request_logs_scheduled_test_started_at_idx ON request_logs (started_at DESC, id DESC) WHERE (request_source = 'scheduled_test');
CREATE INDEX request_logs_started_at_id_idx ON request_logs (started_at DESC, id DESC);
CREATE INDEX request_logs_upstream_model_started_at_idx ON request_logs (upstream_model, started_at DESC, id DESC);
CREATE INDEX request_logs_user_id_started_at_idx ON request_logs (user_id, started_at DESC);
CREATE TRIGGER request_logs_immutable_update BEFORE UPDATE ON request_logs BEGIN
    SELECT RAISE(ABORT, 'request_logs_immutable_update');
END;

CREATE TABLE "request_metering_facts_new" (
    id TEXT NOT NULL CONSTRAINT request_metering_facts_id_storage CHECK (id IS NULL OR (ag_uuid_valid(id))) CHECK (id IS NULL OR instr(id, char(0))=0),
    started_at TEXT NOT NULL CONSTRAINT request_metering_facts_started_at_storage CHECK (started_at IS NULL OR (ag_time_valid(started_at))) CHECK (started_at IS NULL OR instr(started_at, char(0))=0),
    completed_at TEXT NOT NULL CONSTRAINT request_metering_facts_completed_at_storage CHECK (completed_at IS NULL OR (ag_time_valid(completed_at))) CHECK (completed_at IS NULL OR instr(completed_at, char(0))=0),
    user_id TEXT NOT NULL CONSTRAINT request_metering_facts_user_id_storage CHECK (user_id IS NULL OR (ag_uuid_valid(user_id))) CHECK (user_id IS NULL OR instr(user_id, char(0))=0),
    api_key_id TEXT NOT NULL CONSTRAINT request_metering_facts_api_key_id_storage CHECK (api_key_id IS NULL OR (ag_uuid_valid(api_key_id))) CHECK (api_key_id IS NULL OR instr(api_key_id, char(0))=0),
    request_source TEXT NOT NULL CHECK (request_source IS NULL OR instr(request_source, char(0))=0),
    api_format TEXT COLLATE ag_api_format NOT NULL CONSTRAINT request_metering_facts_api_format_storage CHECK (api_format IS NULL OR (api_format IN ('open_ai_chat_completions','open_ai_responses','open_ai_images','anthropic_messages','gemini_generate_content'))) CHECK (api_format IS NULL OR instr(api_format, char(0))=0),
    api_operation TEXT NOT NULL CHECK (api_operation IS NULL OR instr(api_operation, char(0))=0),
    request_protocol TEXT NOT NULL CHECK (request_protocol IS NULL OR instr(request_protocol, char(0))=0),
    client_model TEXT NOT NULL CONSTRAINT request_metering_facts_client_model_storage CHECK (client_model IS NULL OR (length(client_model) <= 300)) CHECK (client_model IS NULL OR instr(client_model, char(0))=0),
    upstream_model TEXT CONSTRAINT request_metering_facts_upstream_model_storage CHECK (upstream_model IS NULL OR (length(upstream_model) <= 300)) CHECK (upstream_model IS NULL OR instr(upstream_model, char(0))=0),
    model_rule_id TEXT CONSTRAINT request_metering_facts_model_rule_id_storage CHECK (model_rule_id IS NULL OR (ag_uuid_valid(model_rule_id))) CHECK (model_rule_id IS NULL OR instr(model_rule_id, char(0))=0),
    channel_group_id TEXT CONSTRAINT request_metering_facts_channel_group_id_storage CHECK (channel_group_id IS NULL OR (ag_uuid_valid(channel_group_id))) CHECK (channel_group_id IS NULL OR instr(channel_group_id, char(0))=0),
    channel_id TEXT CONSTRAINT request_metering_facts_channel_id_storage CHECK (channel_id IS NULL OR (ag_uuid_valid(channel_id))) CHECK (channel_id IS NULL OR instr(channel_id, char(0))=0),
    model_id TEXT CONSTRAINT request_metering_facts_model_id_storage CHECK (model_id IS NULL OR (ag_uuid_valid(model_id))) CHECK (model_id IS NULL OR instr(model_id, char(0))=0),
    outcome TEXT NOT NULL CHECK (outcome IS NULL OR instr(outcome, char(0))=0),
    input_tokens INTEGER,
    cached_input_tokens INTEGER,
    cache_write_tokens INTEGER,
    output_tokens INTEGER,
    reasoning_tokens INTEGER,
    currency TEXT CONSTRAINT request_metering_facts_currency_storage CHECK (currency IS NULL OR (length(currency) <= 3)) CHECK (currency IS NULL OR instr(currency, char(0))=0),
    price_unit_tokens INTEGER,
    price_effective_at TEXT CONSTRAINT request_metering_facts_price_effective_at_storage CHECK (price_effective_at IS NULL OR (ag_time_valid(price_effective_at))) CHECK (price_effective_at IS NULL OR instr(price_effective_at, char(0))=0),
    input_unit_price TEXT CONSTRAINT request_metering_facts_input_unit_price_storage CHECK (input_unit_price IS NULL OR (ag_decimal_valid(input_unit_price, 24, 12))) CHECK (input_unit_price IS NULL OR instr(input_unit_price, char(0))=0),
    cached_input_unit_price TEXT CONSTRAINT request_metering_facts_cached_input_unit_price_storage CHECK (cached_input_unit_price IS NULL OR (ag_decimal_valid(cached_input_unit_price, 24, 12))) CHECK (cached_input_unit_price IS NULL OR instr(cached_input_unit_price, char(0))=0),
    cache_write_unit_price TEXT CONSTRAINT request_metering_facts_cache_write_unit_price_storage CHECK (cache_write_unit_price IS NULL OR (ag_decimal_valid(cache_write_unit_price, 24, 12))) CHECK (cache_write_unit_price IS NULL OR instr(cache_write_unit_price, char(0))=0),
    output_unit_price TEXT CONSTRAINT request_metering_facts_output_unit_price_storage CHECK (output_unit_price IS NULL OR (ag_decimal_valid(output_unit_price, 24, 12))) CHECK (output_unit_price IS NULL OR instr(output_unit_price, char(0))=0),
    cost_amount TEXT CONSTRAINT request_metering_facts_cost_amount_storage CHECK (cost_amount IS NULL OR (ag_decimal_valid(cost_amount, 24, 8))) CHECK (cost_amount IS NULL OR instr(cost_amount, char(0))=0),
    peak_pricing INTEGER NOT NULL CONSTRAINT request_metering_facts_peak_pricing_storage CHECK (peak_pricing IS NULL OR (peak_pricing IN (0,1))),
    amount_state TEXT GENERATED ALWAYS AS (CASE WHEN ag_array_contains(json_array('failed', 'cancelled'), outcome) THEN 'zero_by_policy' WHEN ((cost_amount IS NULL) AND ((outcome = 'rejected') OR (api_operation='web_search'))) THEN 'not_applicable' WHEN (cost_amount IS NULL) THEN 'unknown' WHEN ((model_id IS NOT NULL) AND (currency IS NOT NULL)) THEN 'priced' ELSE 'invalid' END) STORED NOT NULL CHECK (amount_state IS NULL OR instr(amount_state, char(0))=0),
    upstream_credential_id TEXT CONSTRAINT request_metering_facts_upstream_credential_id_storage CHECK (upstream_credential_id IS NULL OR ag_uuid_valid(upstream_credential_id)),
    upstream_outcome TEXT CHECK (upstream_outcome IN ('not_started','completed','interrupted','failed','incomplete','unknown')),
    delivery_outcome TEXT CHECK (delivery_outcome IN ('not_committed','delivered','disconnected','write_failed','transform_failed')),
    usage_state TEXT CHECK (usage_state IN ('final','partial','missing','invalid')),
    upstream_status_code INTEGER CHECK (upstream_status_code BETWEEN 100 AND 599),
    calculated_amount TEXT CHECK (calculated_amount IS NULL OR (ag_decimal_valid(calculated_amount,24,8) AND ag_decimal_cmp(calculated_amount,'0') >= 0)),
    billing_version INTEGER,
    terminal_digest BLOB,
    billing_mode TEXT CHECK (billing_mode IS NULL OR billing_mode IN ('token', 'per_image', 'per_second', 'per_request')),
    flat_unit_price TEXT CHECK (flat_unit_price IS NULL OR (ag_decimal_valid(flat_unit_price, 24, 12) AND ag_decimal_cmp(flat_unit_price, '0') >= 0 AND instr(flat_unit_price, char(0))=0)),
    billable_units TEXT CHECK (billable_units IS NULL OR (ag_decimal_valid(billable_units, 24, 6) AND ag_decimal_cmp(billable_units, '0') >= 0 AND instr(billable_units, char(0))=0)),
    CONSTRAINT request_metering_facts_upstream_credential_id_fkey FOREIGN KEY (upstream_credential_id) REFERENCES upstream_credentials (id) ON DELETE RESTRICT,
    CONSTRAINT request_metering_facts_cache_write_unit_price_check CHECK ((ag_decimal_cmp(cache_write_unit_price, '0') >= 0)),
    CONSTRAINT request_metering_facts_cached_input_unit_price_check CHECK ((ag_decimal_cmp(cached_input_unit_price, '0') >= 0)),
    CONSTRAINT request_metering_facts_check CHECK ((completed_at >= started_at)),
    CONSTRAINT request_metering_facts_check1 CHECK (((cached_input_tokens >= 0) AND (cached_input_tokens <= input_tokens))),
    CONSTRAINT request_metering_facts_check2 CHECK (((cache_write_tokens >= 0) AND (cache_write_tokens <= input_tokens))),
    CONSTRAINT request_metering_facts_check3 CHECK (((reasoning_tokens >= 0) AND (reasoning_tokens <= output_tokens))),
    CONSTRAINT request_metering_facts_check4 CHECK (((cached_input_tokens IS NULL) OR (input_tokens IS NOT NULL))),
    CONSTRAINT request_metering_facts_check5 CHECK (((cache_write_tokens IS NULL) OR (input_tokens IS NOT NULL))),
    CONSTRAINT request_metering_facts_check6 CHECK (((reasoning_tokens IS NULL) OR (output_tokens IS NOT NULL))),
    CONSTRAINT request_metering_facts_cost_amount_check CHECK ((ag_decimal_cmp(cost_amount, '0') >= 0)),
    CONSTRAINT request_metering_facts_currency_check CHECK ((currency = 'USD')),
    CONSTRAINT request_metering_facts_input_tokens_check CHECK ((input_tokens >= 0)),
    CONSTRAINT request_metering_facts_input_unit_price_check CHECK ((ag_decimal_cmp(input_unit_price, '0') >= 0)),
    CONSTRAINT request_metering_facts_outcome_check CHECK (ag_array_contains(json_array('succeeded', 'failed', 'rejected', 'cancelled'), outcome)),
    CONSTRAINT request_metering_facts_output_tokens_check CHECK ((output_tokens >= 0)),
    CONSTRAINT request_metering_facts_output_unit_price_check CHECK ((ag_decimal_cmp(output_unit_price, '0') >= 0)),
    CONSTRAINT request_metering_facts_price_unit_tokens_check CHECK ((price_unit_tokens > 0)),
    CONSTRAINT request_metering_facts_request_protocol_check CHECK (ag_array_contains(json_array('non_stream', 'sse', 'websocket'), request_protocol)),
    CONSTRAINT request_metering_facts_request_source_check CHECK (ag_array_contains(json_array('client', 'scheduled_test'), request_source)),
    CONSTRAINT request_metering_operation_format_check CHECK (
        (api_format='open_ai_chat_completions' AND api_operation='chat_completion')
        OR (api_format='open_ai_responses' AND api_operation IN ('responses','responses-ws','web_search'))
        OR (api_format='open_ai_images' AND api_operation IN ('images_generation','images_edit'))
        OR (api_format='anthropic_messages' AND api_operation='anthropic_messages')
        OR (api_format='gemini_generate_content' AND api_operation='gemini_generate_content')
    ),
    CONSTRAINT request_metering_prices_check CHECK ((((currency IS NULL) AND (price_unit_tokens IS NULL) AND (price_effective_at IS NULL) AND (input_unit_price IS NULL) AND (cached_input_unit_price IS NULL) AND (cache_write_unit_price IS NULL) AND (output_unit_price IS NULL)) OR ((currency IS NOT NULL) AND (price_unit_tokens IS NOT NULL) AND (price_effective_at IS NOT NULL) AND (input_unit_price IS NOT NULL) AND (cached_input_unit_price IS NOT NULL) AND (cache_write_unit_price IS NOT NULL) AND (output_unit_price IS NOT NULL)))),
    CONSTRAINT request_metering_zero_policy_check CHECK (((NOT ag_array_contains(json_array('failed', 'cancelled'), outcome)) OR ((cost_amount IS NOT NULL) AND (ag_decimal_cmp(cost_amount, '0') = 0)))),
    CONSTRAINT request_metering_facts_pkey PRIMARY KEY (id),
    CONSTRAINT request_metering_facts_api_key_id_fkey FOREIGN KEY (api_key_id) REFERENCES api_keys (id) ON DELETE RESTRICT,
    CONSTRAINT request_metering_facts_channel_group_id_fkey FOREIGN KEY (channel_group_id) REFERENCES group_identity_registry (id) ON DELETE RESTRICT,
    CONSTRAINT request_metering_facts_channel_id_fkey FOREIGN KEY (channel_id) REFERENCES channel_identity_registry (id) ON DELETE RESTRICT,
    CONSTRAINT request_metering_facts_model_id_fkey FOREIGN KEY (model_id) REFERENCES models (id) ON DELETE RESTRICT,
    CONSTRAINT request_metering_facts_model_rule_id_fkey FOREIGN KEY (model_rule_id) REFERENCES model_rule_identity_registry (id) ON DELETE RESTRICT,
    CONSTRAINT request_metering_facts_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE RESTRICT
) STRICT;

INSERT INTO request_metering_facts_new (
    id, started_at, completed_at, user_id, api_key_id, request_source, api_format, api_operation,
    request_protocol, client_model, upstream_model, model_rule_id, channel_group_id, channel_id,
    model_id, outcome, input_tokens, cached_input_tokens, cache_write_tokens, output_tokens,
    reasoning_tokens, currency, price_unit_tokens, price_effective_at, input_unit_price,
    cached_input_unit_price, cache_write_unit_price, output_unit_price, cost_amount, peak_pricing,
    upstream_credential_id, upstream_outcome, delivery_outcome, usage_state, upstream_status_code,
    calculated_amount, billing_version, terminal_digest, billing_mode, flat_unit_price, billable_units
)
SELECT
    id, started_at, completed_at, user_id, api_key_id, request_source, api_format, api_operation,
    request_protocol, client_model, upstream_model, model_rule_id, channel_group_id, channel_id,
    model_id, outcome, input_tokens, cached_input_tokens, cache_write_tokens, output_tokens,
    reasoning_tokens, currency, price_unit_tokens, price_effective_at, input_unit_price,
    cached_input_unit_price, cache_write_unit_price, output_unit_price, cost_amount, peak_pricing,
    upstream_credential_id, upstream_outcome, delivery_outcome, usage_state, upstream_status_code,
    calculated_amount, billing_version, terminal_digest, billing_mode, flat_unit_price, billable_units
FROM request_metering_facts;
DROP TABLE request_metering_facts;
ALTER TABLE request_metering_facts_new RENAME TO request_metering_facts;

CREATE INDEX request_metering_channel_time_idx ON request_metering_facts (channel_id, started_at);
CREATE INDEX request_metering_key_time_idx ON request_metering_facts (api_key_id, started_at);
CREATE INDEX request_metering_reconciliation_idx ON request_metering_facts (amount_state, id) WHERE ag_array_contains(json_array('unknown', 'invalid'), amount_state);
CREATE INDEX request_metering_time_idx ON request_metering_facts (started_at);
CREATE INDEX request_metering_user_time_idx ON request_metering_facts (user_id, started_at);
CREATE INDEX request_metering_facts_upstream_credential_id_idx ON request_metering_facts (upstream_credential_id) WHERE upstream_credential_id IS NOT NULL;
CREATE TRIGGER request_metering_facts_immutable_delete BEFORE DELETE ON request_metering_facts BEGIN
    SELECT RAISE(ABORT, 'request_metering_facts_immutable_delete');
END;
CREATE TRIGGER request_metering_facts_immutable_update BEFORE UPDATE ON request_metering_facts BEGIN
    SELECT RAISE(ABORT, 'request_metering_facts_immutable_update');
END;

CREATE TRIGGER models_tombstone BEFORE UPDATE ON models
WHEN OLD.deleted_at IS NOT NULL OR (
    NEW.deleted_at IS NOT NULL AND (
        EXISTS (SELECT 1 FROM channel_capabilities WHERE test_pricing_model_id=NEW.id AND deleted_at IS NULL)
        OR EXISTS (SELECT 1 FROM model_routing_profiles p JOIN model_operation_rules r
                   ON r.model_routing_profile_id=p.id WHERE p.model_id=NEW.id AND r.enabled)
    )
) BEGIN
    SELECT RAISE(ABORT,'models_tombstone');
END;

CREATE TRIGGER request_settlements_validate BEFORE INSERT ON request_settlements BEGIN
    SELECT RAISE(ABORT, 'request_settlements_eligibility_check')
    WHERE NOT EXISTS (
        SELECT 1 FROM request_metering_facts f JOIN api_keys k ON k.id=f.api_key_id AND k.user_id=f.user_id
        WHERE f.id=NEW.request_id AND f.amount_state IN ('priced','zero_by_policy')
          AND f.cost_amount IS NEW.cost_amount AND f.currency IS NEW.currency
    );
END;
