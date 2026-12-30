CREATE TEMP TABLE transport_bindings (
    credential_id TEXT UNIQUE,
    transport_kind TEXT NOT NULL,
    kinds INTEGER NOT NULL CONSTRAINT mixed_transport_kinds_unify_or_split_before_upgrade CHECK (kinds = 1)
) STRICT;

-- The NULL group represents all anonymous channels, including disabled ones.
INSERT INTO transport_bindings
SELECT c.credential_id, min(a.transport_kind), count(DISTINCT a.transport_kind)
FROM upstream_channels c
JOIN upstream_accesses a ON a.id = c.access_id
WHERE c.deleted_at IS NULL AND a.deleted_at IS NULL
GROUP BY c.credential_id;

ALTER TABLE upstream_credentials
    ADD COLUMN transport_kind TEXT CHECK (transport_kind IN ('go', 'rust'));
ALTER TABLE oauth_flows
    ADD COLUMN transport_kind TEXT CHECK (transport_kind IN ('go', 'rust'));

CREATE TEMP TABLE transport_defaults AS
SELECT previous, COALESCE((SELECT transport_kind FROM transport_bindings WHERE credential_id IS NULL), previous) AS effective
FROM (
    SELECT COALESCE(value->'upstream'->>'maintenance_transport', value->'upstream'->>'default_transport', 'go') AS previous
    FROM system_settings WHERE setting_key = 'forwarding_policy'
) policy;

-- Unbound credentials have only used the old maintenance transport.
WITH choices AS (
    SELECT u.id, COALESCE(b.transport_kind, d.previous) AS kind, d.effective
    FROM upstream_credentials u
    LEFT JOIN transport_bindings b ON b.credential_id = u.id
    CROSS JOIN transport_defaults d
    WHERE u.deleted_at IS NULL
)
UPDATE upstream_credentials AS u
SET transport_kind = c.kind, updated_at = ag_now()
FROM choices c
WHERE u.id = c.id AND c.kind <> c.effective;

UPDATE system_settings
SET value = json_set(json_remove(value, '$.upstream.maintenance_transport'), '$.upstream.default_transport', d.effective),
    updated_at = ag_now()
FROM transport_defaults d
WHERE setting_key = 'forwarding_policy';

DROP TABLE temp.transport_defaults;
DROP TABLE temp.transport_bindings;
