CREATE TEMP TABLE transport_bindings (
    credential_id uuid UNIQUE,
    transport_kind text NOT NULL,
    kinds bigint NOT NULL CONSTRAINT mixed_transport_kinds_unify_or_split_before_upgrade CHECK (kinds = 1)
) ON COMMIT DROP;

-- The NULL group represents all anonymous channels, including disabled ones.
INSERT INTO transport_bindings
SELECT c.credential_id, min(a.transport_kind), count(DISTINCT a.transport_kind)
FROM public.upstream_channels c
JOIN public.upstream_accesses a ON a.id = c.access_id
WHERE c.deleted_at IS NULL AND a.deleted_at IS NULL
GROUP BY c.credential_id;

ALTER TABLE public.upstream_credentials
    ADD COLUMN transport_kind text CHECK (transport_kind IN ('go', 'rust'));
ALTER TABLE public.oauth_flows
    ADD COLUMN transport_kind text CHECK (transport_kind IN ('go', 'rust'));

CREATE TEMP TABLE transport_defaults ON COMMIT DROP AS
SELECT previous, COALESCE((SELECT transport_kind FROM transport_bindings WHERE credential_id IS NULL), previous) AS effective
FROM (
    SELECT COALESCE(value->'upstream'->>'maintenance_transport', value->'upstream'->>'default_transport', 'go') AS previous
    FROM public.system_settings WHERE setting_key = 'forwarding_policy'
) policy;

-- Unbound credentials have only used the old maintenance transport.
WITH choices AS (
    SELECT u.id, COALESCE(b.transport_kind, d.previous) AS kind, d.effective
    FROM public.upstream_credentials u
    LEFT JOIN transport_bindings b ON b.credential_id = u.id
    CROSS JOIN transport_defaults d
    WHERE u.deleted_at IS NULL
)
UPDATE public.upstream_credentials u
SET transport_kind = c.kind
FROM choices c
WHERE u.id = c.id AND c.kind <> c.effective;

UPDATE public.system_settings
SET value = jsonb_set(value #- '{upstream,maintenance_transport}', '{upstream,default_transport}', to_jsonb(d.effective))
FROM transport_defaults d
WHERE setting_key = 'forwarding_policy';
