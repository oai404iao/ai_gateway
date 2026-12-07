ALTER TABLE public.request_logs DROP COLUMN IF EXISTS fast_mode;
ALTER TABLE public.request_logs ADD COLUMN requested_service_tier character varying(32);
ALTER TABLE public.request_logs ADD COLUMN service_tier character varying(32);
