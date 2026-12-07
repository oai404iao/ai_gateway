ALTER TABLE request_logs DROP COLUMN fast_mode;
ALTER TABLE request_logs ADD COLUMN requested_service_tier TEXT CONSTRAINT request_logs_requested_service_tier_storage CHECK (requested_service_tier IS NULL OR (length(requested_service_tier) <= 32)) CHECK (requested_service_tier IS NULL OR instr(requested_service_tier, char(0))=0);
ALTER TABLE request_logs ADD COLUMN service_tier TEXT CONSTRAINT request_logs_service_tier_storage CHECK (service_tier IS NULL OR (length(service_tier) <= 32)) CHECK (service_tier IS NULL OR instr(service_tier, char(0))=0);
