ALTER TABLE public.models DISABLE TRIGGER models_enforce_tombstone_lifecycle;

UPDATE public.models AS m
SET advanced_billing = jsonb_set(
    jsonb_set(
        m.advanced_billing,
        '{request_multipliers}',
        COALESCE(
            (
                SELECT jsonb_agg(elem ORDER BY ord)
                FROM jsonb_array_elements(m.advanced_billing->'request_multipliers') WITH ORDINALITY AS t(elem, ord)
                WHERE elem->>'json_pointer' IS DISTINCT FROM '/service_tier'
            ),
            '[]'::jsonb
        ),
        true
    ),
    '{service_tiers}',
    COALESCE(
        CASE
            WHEN jsonb_typeof(m.advanced_billing->'service_tiers') = 'array'
            THEN m.advanced_billing->'service_tiers'
            ELSE '[]'::jsonb
        END,
        '[]'::jsonb
    ) || COALESCE(
        (
            SELECT jsonb_agg(
                jsonb_build_object(
                    'id', migrated.tier_id,
                    'enabled', true,
                    'multiplier', migrated.multiplier
                )
                ORDER BY migrated.first_ord
            )
            FROM (
                SELECT DISTINCT ON (candidate.tier_id)
                    candidate.tier_id,
                    candidate.multiplier,
                    candidate.ord AS first_ord
                FROM (
                    SELECT
                        CASE
                            WHEN lower(btrim(elem->>'value')) = 'auto' THEN 'default'
                            ELSE lower(btrim(elem->>'value'))
                        END AS tier_id,
                        elem->'multiplier' AS multiplier,
                        elem->>'multiplier' AS multiplier_text,
                        ord
                    FROM jsonb_array_elements(m.advanced_billing->'request_multipliers') WITH ORDINALITY AS t(elem, ord)
                    WHERE elem->>'json_pointer' = '/service_tier'
                      AND jsonb_typeof(elem->'value') = 'string'
                      AND jsonb_typeof(elem->'multiplier') IN ('string', 'number')
                ) AS candidate
                WHERE candidate.tier_id ~ '^[a-z][a-z0-9_-]{0,31}$'
                  AND candidate.multiplier_text ~ '^[0-9]+(\.[0-9]+)?$'
                  AND candidate.multiplier_text::numeric > 0
                  AND NOT EXISTS (
                      SELECT 1
                      FROM jsonb_array_elements(
                          CASE
                              WHEN jsonb_typeof(m.advanced_billing->'service_tiers') = 'array'
                              THEN m.advanced_billing->'service_tiers'
                              ELSE '[]'::jsonb
                          END
                      ) AS existing(tier)
                      WHERE existing.tier->>'id' = candidate.tier_id
                         OR (candidate.tier_id = 'fast' AND existing.tier->>'id' = 'priority')
                         OR (candidate.tier_id = 'priority' AND existing.tier->>'id' = 'fast')
                  )
                ORDER BY candidate.tier_id, candidate.ord
            ) AS migrated
        ),
        '[]'::jsonb
    ),
    true
)
WHERE jsonb_typeof(m.advanced_billing->'request_multipliers') = 'array'
  AND EXISTS (
      SELECT 1
      FROM jsonb_array_elements(m.advanced_billing->'request_multipliers') AS elem
      WHERE elem->>'json_pointer' = '/service_tier'
  );

ALTER TABLE public.models ENABLE TRIGGER models_enforce_tombstone_lifecycle;
