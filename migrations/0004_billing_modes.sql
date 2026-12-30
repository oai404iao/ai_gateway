ALTER TABLE public.models
    ADD COLUMN billing_mode text NOT NULL DEFAULT 'token'
        CONSTRAINT models_billing_mode_check CHECK (billing_mode IN ('token', 'per_image', 'per_second', 'per_request')),
    ADD COLUMN flat_unit_price numeric(24,12) NOT NULL DEFAULT 0
        CONSTRAINT models_flat_unit_price_check CHECK (flat_unit_price >= (0)::numeric);

ALTER TABLE public.request_logs
    ADD COLUMN billing_mode text
        CONSTRAINT request_logs_billing_mode_check CHECK (billing_mode IS NULL OR billing_mode IN ('token', 'per_image', 'per_second', 'per_request')),
    ADD COLUMN flat_unit_price numeric(24,12)
        CONSTRAINT request_logs_flat_unit_price_check CHECK (flat_unit_price IS NULL OR flat_unit_price >= (0)::numeric),
    ADD COLUMN billable_units numeric(24,6)
        CONSTRAINT request_logs_billable_units_check CHECK (billable_units IS NULL OR billable_units >= (0)::numeric);

ALTER TABLE public.request_metering_facts
    ADD COLUMN billing_mode text
        CONSTRAINT request_metering_facts_billing_mode_check CHECK (billing_mode IS NULL OR billing_mode IN ('token', 'per_image', 'per_second', 'per_request')),
    ADD COLUMN flat_unit_price numeric(24,12)
        CONSTRAINT request_metering_facts_flat_unit_price_check CHECK (flat_unit_price IS NULL OR flat_unit_price >= (0)::numeric),
    ADD COLUMN billable_units numeric(24,6)
        CONSTRAINT request_metering_facts_billable_units_check CHECK (billable_units IS NULL OR billable_units >= (0)::numeric);
