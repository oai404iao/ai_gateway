ALTER TABLE request_logs ADD COLUMN response_model TEXT
    CONSTRAINT request_logs_response_model_storage CHECK (response_model IS NULL OR (length(response_model) <= 300 AND instr(response_model, char(0))=0));
