ALTER TABLE public.channel_capabilities
    DROP CONSTRAINT channel_capabilities_operation_check,
    ADD CONSTRAINT channel_capabilities_operation_check CHECK (operation = ANY (ARRAY['chat_completion'::text, 'responses'::text, 'responses-ws'::text, 'web_search'::text, 'images_edit'::text, 'images_generation'::text, 'anthropic_messages'::text, 'gemini_generate_content'::text])),
    DROP CONSTRAINT channel_capabilities_probe_check,
    ADD CONSTRAINT channel_capabilities_probe_check CHECK ((test_model IS NULL) OR (operation = ANY (ARRAY['chat_completion'::text, 'responses'::text, 'anthropic_messages'::text, 'gemini_generate_content'::text])));

ALTER TABLE public.model_operation_rules
    DROP CONSTRAINT model_operation_rules_operation_check,
    ADD CONSTRAINT model_operation_rules_operation_check CHECK (operation = ANY (ARRAY['chat_completion'::text, 'responses'::text, 'responses-ws'::text, 'web_search'::text, 'images_edit'::text, 'images_generation'::text, 'anthropic_messages'::text, 'gemini_generate_content'::text]));

ALTER TABLE public.request_logs
    DROP CONSTRAINT request_logs_api_operation_format_check,
    ADD CONSTRAINT request_logs_api_operation_format_check CHECK (
        ((api_format = 'open_ai_chat_completions'::public.api_format) AND (api_operation = 'chat_completion'::text))
        OR ((api_format = 'open_ai_responses'::public.api_format) AND (api_operation = ANY (ARRAY['responses'::text, 'responses-ws'::text, 'web_search'::text])))
        OR ((api_format = 'open_ai_images'::public.api_format) AND (api_operation = ANY (ARRAY['images_generation'::text, 'images_edit'::text])))
        OR ((api_format = 'anthropic_messages'::public.api_format) AND (api_operation = 'anthropic_messages'::text))
        OR ((api_format = 'gemini_generate_content'::public.api_format) AND (api_operation = 'gemini_generate_content'::text))
    );

ALTER TABLE public.request_metering_facts
    DROP CONSTRAINT request_metering_operation_format_check,
    ADD CONSTRAINT request_metering_operation_format_check CHECK (
        ((api_format = 'open_ai_chat_completions'::public.api_format) AND (api_operation = 'chat_completion'::text))
        OR ((api_format = 'open_ai_responses'::public.api_format) AND (api_operation = ANY (ARRAY['responses'::text, 'responses-ws'::text, 'web_search'::text])))
        OR ((api_format = 'open_ai_images'::public.api_format) AND (api_operation = ANY (ARRAY['images_generation'::text, 'images_edit'::text])))
        OR ((api_format = 'anthropic_messages'::public.api_format) AND (api_operation = 'anthropic_messages'::text))
        OR ((api_format = 'gemini_generate_content'::public.api_format) AND (api_operation = 'gemini_generate_content'::text))
    );
