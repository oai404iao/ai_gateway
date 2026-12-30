ALTER TABLE public.upstream_credentials
    ADD COLUMN proxy_id uuid REFERENCES public.proxies(id) ON DELETE RESTRICT;

UPDATE public.upstream_credentials u
SET proxy_id = o.proxy_id
FROM public.oauth_credentials o
WHERE o.credential_id = u.id
  AND o.proxy_id IS NOT NULL
  AND u.deleted_at IS NULL;

UPDATE public.upstream_credentials u
SET proxy_id = (
    SELECT a.proxy_id
    FROM public.upstream_channels c
    JOIN public.upstream_accesses a ON a.id = c.access_id
    WHERE c.credential_id = u.id
      AND c.deleted_at IS NULL
      AND a.proxy_id IS NOT NULL
    ORDER BY c.id
    LIMIT 1
)
WHERE u.proxy_id IS NULL
  AND u.deleted_at IS NULL
  AND EXISTS (
      SELECT 1
      FROM public.upstream_channels c
      JOIN public.upstream_accesses a ON a.id = c.access_id
      WHERE c.credential_id = u.id
        AND c.deleted_at IS NULL
        AND a.proxy_id IS NOT NULL
  );

UPDATE public.oauth_credentials
SET proxy_id = NULL
WHERE proxy_id IS NOT NULL
  AND deleted_at IS NULL;

UPDATE public.upstream_accesses
SET proxy_id = NULL
WHERE proxy_id IS NOT NULL
  AND deleted_at IS NULL;
