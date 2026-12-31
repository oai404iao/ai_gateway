ALTER TABLE public.channel_capabilities
    ADD COLUMN responses_continuation text NOT NULL DEFAULT 'off'
    CHECK (responses_continuation IN ('off', 'observe', 'auto'));

ALTER TABLE public.model_capability_candidates ADD COLUMN target_operation text;
UPDATE public.model_capability_candidates SET target_operation = operation;
ALTER TABLE public.model_capability_candidates
    ALTER COLUMN target_operation SET NOT NULL,
    DROP CONSTRAINT model_capability_candidates_capability_fk,
    ADD CONSTRAINT model_capability_candidates_capability_fk
        FOREIGN KEY (capability_id, target_operation)
        REFERENCES public.channel_capabilities(id, operation) ON DELETE RESTRICT;

ALTER TABLE public.request_logs ADD COLUMN target_operation text, ADD COLUMN dispatch text;
