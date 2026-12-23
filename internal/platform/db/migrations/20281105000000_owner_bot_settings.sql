-- +goose Up

-- What a Bot's computer needs to run it. The folder it works in stays on that computer.
ALTER TABLE public.owner_bots
    ADD COLUMN provider text DEFAULT 'claude'::text NOT NULL,
    ADD COLUMN model text DEFAULT ''::text NOT NULL,
    ADD COLUMN instructions text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT owner_bots_provider_check CHECK (((char_length(provider) >= 1) AND (char_length(provider) <= 64))),
    ADD CONSTRAINT owner_bots_model_check CHECK ((char_length(model) <= 256)),
    ADD CONSTRAINT owner_bots_instructions_check CHECK ((octet_length(instructions) <= 32768));
