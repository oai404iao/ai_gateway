DROP TRIGGER models_tombstone;

UPDATE models
SET
    advanced_billing = json_set(
        json_set(
            models.advanced_billing,
            '$.request_multipliers',
            json((
                SELECT json_group_array(json(req.value))
                FROM json_each(models.advanced_billing, '$.request_multipliers') AS req
                WHERE json_extract(req.value, '$.json_pointer') IS NOT '/service_tier'
            ))
        ),
        '$.service_tiers',
        json((
            SELECT json_group_array(json(item))
            FROM (
                SELECT existing.value AS item
                FROM json_each(
                    CASE
                        WHEN json_type(models.advanced_billing, '$.service_tiers') = 'array'
                        THEN json_extract(models.advanced_billing, '$.service_tiers')
                        ELSE '[]'
                    END
                ) AS existing
                UNION ALL
                SELECT json_object(
                    'id', candidate.tier_id,
                    'enabled', json('true'),
                    'multiplier', candidate.multiplier
                ) AS item
                FROM (
                    SELECT
                        req.key AS ord,
                        CASE
                            WHEN lower(trim(json_extract(req.value, '$.value'))) = 'auto' THEN 'default'
                            ELSE lower(trim(json_extract(req.value, '$.value')))
                        END AS tier_id,
                        json_extract(req.value, '$.multiplier') AS multiplier,
                        json_type(req.value, '$.multiplier') AS multiplier_type
                    FROM json_each(models.advanced_billing, '$.request_multipliers') AS req
                    WHERE json_extract(req.value, '$.json_pointer') = '/service_tier'
                      AND json_type(req.value, '$.value') = 'text'
                ) AS candidate
                WHERE candidate.tier_id GLOB '[a-z]*'
                  AND candidate.tier_id NOT GLOB '*[^a-z0-9_-]*'
                  AND length(candidate.tier_id) <= 32
                  AND candidate.multiplier_type IN ('text', 'integer', 'real')
                  AND CAST(candidate.multiplier AS TEXT) GLOB '[0-9]*'
                  AND CAST(candidate.multiplier AS TEXT) NOT GLOB '*[^0-9.]*'
                  AND CAST(candidate.multiplier AS REAL) > 0
                  AND NOT EXISTS (
                      SELECT 1
                      FROM json_each(
                          CASE
                              WHEN json_type(models.advanced_billing, '$.service_tiers') = 'array'
                              THEN json_extract(models.advanced_billing, '$.service_tiers')
                              ELSE '[]'
                          END
                      ) AS existing_check
                      WHERE json_extract(existing_check.value, '$.id') = candidate.tier_id
                         OR (candidate.tier_id = 'fast' AND json_extract(existing_check.value, '$.id') = 'priority')
                         OR (candidate.tier_id = 'priority' AND json_extract(existing_check.value, '$.id') = 'fast')
                  )
                  AND NOT EXISTS (
                      SELECT 1
                      FROM json_each(models.advanced_billing, '$.request_multipliers') AS earlier
                      WHERE earlier.key < candidate.ord
                        AND json_extract(earlier.value, '$.json_pointer') = '/service_tier'
                        AND json_type(earlier.value, '$.value') = 'text'
                        AND (
                            CASE
                                WHEN lower(trim(json_extract(earlier.value, '$.value'))) = 'auto' THEN 'default'
                                ELSE lower(trim(json_extract(earlier.value, '$.value')))
                            END
                        ) = candidate.tier_id
                        AND json_type(earlier.value, '$.multiplier') IN ('text', 'integer', 'real')
                        AND CAST(json_extract(earlier.value, '$.multiplier') AS TEXT) GLOB '[0-9]*'
                        AND CAST(json_extract(earlier.value, '$.multiplier') AS TEXT) NOT GLOB '*[^0-9.]*'
                        AND CAST(json_extract(earlier.value, '$.multiplier') AS REAL) > 0
                  )
            )
        ))
    ),
    updated_at = ag_now()
WHERE json_type(models.advanced_billing, '$.request_multipliers') = 'array'
  AND EXISTS (
      SELECT 1
      FROM json_each(models.advanced_billing, '$.request_multipliers') AS req
      WHERE json_extract(req.value, '$.json_pointer') = '/service_tier'
  );

CREATE TRIGGER models_tombstone BEFORE UPDATE ON models
WHEN OLD.deleted_at IS NOT NULL OR (
    NEW.deleted_at IS NOT NULL AND (
        EXISTS (SELECT 1 FROM channel_capabilities WHERE test_pricing_model_id=NEW.id AND deleted_at IS NULL)
        OR EXISTS (SELECT 1 FROM model_routing_profiles p JOIN model_operation_rules r
                   ON r.model_routing_profile_id=p.id WHERE p.model_id=NEW.id AND r.enabled)
    )
) BEGIN
    SELECT RAISE(ABORT,'models_tombstone');
END;
