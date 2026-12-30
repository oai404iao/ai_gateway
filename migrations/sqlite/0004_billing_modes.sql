ALTER TABLE models
    ADD COLUMN billing_mode TEXT NOT NULL DEFAULT 'token'
        CHECK (billing_mode IN ('token', 'per_image', 'per_second', 'per_request'));

ALTER TABLE models
    ADD COLUMN flat_unit_price TEXT NOT NULL DEFAULT '0'
        CHECK (ag_decimal_valid(flat_unit_price, 24, 12) AND ag_decimal_cmp(flat_unit_price, '0') >= 0 AND instr(flat_unit_price, char(0))=0);

ALTER TABLE request_logs
    ADD COLUMN billing_mode TEXT
        CHECK (billing_mode IS NULL OR billing_mode IN ('token', 'per_image', 'per_second', 'per_request'));

ALTER TABLE request_logs
    ADD COLUMN flat_unit_price TEXT
        CHECK (flat_unit_price IS NULL OR (ag_decimal_valid(flat_unit_price, 24, 12) AND ag_decimal_cmp(flat_unit_price, '0') >= 0 AND instr(flat_unit_price, char(0))=0));

ALTER TABLE request_logs
    ADD COLUMN billable_units TEXT
        CHECK (billable_units IS NULL OR (ag_decimal_valid(billable_units, 24, 6) AND ag_decimal_cmp(billable_units, '0') >= 0 AND instr(billable_units, char(0))=0));

ALTER TABLE request_metering_facts
    ADD COLUMN billing_mode TEXT
        CHECK (billing_mode IS NULL OR billing_mode IN ('token', 'per_image', 'per_second', 'per_request'));

ALTER TABLE request_metering_facts
    ADD COLUMN flat_unit_price TEXT
        CHECK (flat_unit_price IS NULL OR (ag_decimal_valid(flat_unit_price, 24, 12) AND ag_decimal_cmp(flat_unit_price, '0') >= 0 AND instr(flat_unit_price, char(0))=0));

ALTER TABLE request_metering_facts
    ADD COLUMN billable_units TEXT
        CHECK (billable_units IS NULL OR (ag_decimal_valid(billable_units, 24, 6) AND ag_decimal_cmp(billable_units, '0') >= 0 AND instr(billable_units, char(0))=0));
