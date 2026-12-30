ALTER TABLE upstream_credentials
    ADD COLUMN proxy_id TEXT REFERENCES proxies(id) ON DELETE RESTRICT CHECK (proxy_id IS NULL OR (ag_uuid_valid(proxy_id) AND instr(proxy_id, char(0))=0));

UPDATE upstream_credentials
SET proxy_id = (
    SELECT o.proxy_id
    FROM oauth_credentials o
    WHERE o.credential_id = upstream_credentials.id
)
WHERE deleted_at IS NULL
  AND EXISTS (
      SELECT 1
      FROM oauth_credentials o
      WHERE o.credential_id = upstream_credentials.id
        AND o.proxy_id IS NOT NULL
  );

UPDATE upstream_credentials
SET proxy_id = (
    SELECT a.proxy_id
    FROM upstream_channels c
    JOIN upstream_accesses a ON a.id = c.access_id
    WHERE c.credential_id = upstream_credentials.id
      AND c.deleted_at IS NULL
      AND a.proxy_id IS NOT NULL
    ORDER BY c.id
    LIMIT 1
)
WHERE proxy_id IS NULL
  AND deleted_at IS NULL
  AND EXISTS (
      SELECT 1
      FROM upstream_channels c
      JOIN upstream_accesses a ON a.id = c.access_id
      WHERE c.credential_id = upstream_credentials.id
        AND c.deleted_at IS NULL
        AND a.proxy_id IS NOT NULL
  );

UPDATE oauth_credentials
SET proxy_id = NULL, updated_at = ag_now()
WHERE proxy_id IS NOT NULL
  AND deleted_at IS NULL;

UPDATE upstream_accesses
SET proxy_id = NULL, updated_at = ag_now()
WHERE proxy_id IS NOT NULL
  AND deleted_at IS NULL;
