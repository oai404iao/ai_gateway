ALTER TABLE public.upstream_credentials
    ADD COLUMN session_identity_mapping_enabled boolean NOT NULL DEFAULT false;

CREATE TABLE public.credential_identity_mappings (
    credential_id uuid NOT NULL REFERENCES public.upstream_credentials(id) ON DELETE CASCADE,
    identity_type text NOT NULL CHECK (identity_type IN ('session', 'turn', 'context_window')),
    client_identity text NOT NULL CHECK (length(client_identity) BETWEEN 1 AND 512),
    gateway_identity text NOT NULL CHECK (length(gateway_identity) BETWEEN 1 AND 128),
    created_at timestamp with time zone NOT NULL DEFAULT now(),
    PRIMARY KEY (credential_id, identity_type, client_identity),
    UNIQUE (credential_id, identity_type, gateway_identity)
);
