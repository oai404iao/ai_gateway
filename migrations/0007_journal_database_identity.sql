CREATE TABLE public._gateway_journal_identity (
    singleton boolean PRIMARY KEY CHECK (singleton),
    database_id uuid NOT NULL DEFAULT gen_random_uuid()
);

INSERT INTO public._gateway_journal_identity (singleton) VALUES (true);
