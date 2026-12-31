CREATE TABLE public.transform_scripts (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    sdk_version integer NOT NULL,
    source text NOT NULL,
    active_version integer,
    updated_at timestamptz NOT NULL
);

CREATE TABLE public.transform_script_versions (
    script_id uuid NOT NULL REFERENCES public.transform_scripts(id),
    version integer NOT NULL CHECK (version > 0),
    sdk_version integer NOT NULL,
    source text NOT NULL,
    hooks jsonb NOT NULL CHECK (jsonb_typeof(hooks) = 'array'),
    config_schema jsonb NOT NULL CHECK (jsonb_typeof(config_schema) = 'object'),
    digest text NOT NULL,
    published_by uuid NOT NULL REFERENCES public.users(id),
    published_at timestamptz NOT NULL,
    PRIMARY KEY (script_id, version)
);

ALTER TABLE public.transform_scripts ADD FOREIGN KEY (id, active_version)
    REFERENCES public.transform_script_versions(script_id, version);

CREATE TABLE public.capability_scripts (
    capability_id uuid NOT NULL REFERENCES public.channel_capabilities(id),
    position integer NOT NULL CHECK (position >= 0),
    script_id uuid NOT NULL REFERENCES public.transform_scripts(id),
    enabled boolean NOT NULL,
    config jsonb NOT NULL CHECK (jsonb_typeof(config) = 'object'),
    PRIMARY KEY (capability_id, position)
);
CREATE INDEX capability_scripts_script_idx ON public.capability_scripts(script_id);
