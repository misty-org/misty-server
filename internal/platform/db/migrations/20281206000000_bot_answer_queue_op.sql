-- +goose Up

ALTER TABLE public.owner_queued_messages
    DROP CONSTRAINT owner_queued_messages_op_check,
    ADD CONSTRAINT owner_queued_messages_op_check CHECK ((op = ANY (ARRAY[
        'conversation.message'::text,
        'bot.message'::text,
        'bot.job'::text,
        'bot.automation'::text,
        'bot.delegate'::text,
        'bot.answer'::text
    ])));

-- +goose Down

DELETE FROM public.owner_queued_messages WHERE op = 'bot.answer';
ALTER TABLE public.owner_queued_messages
    DROP CONSTRAINT owner_queued_messages_op_check,
    ADD CONSTRAINT owner_queued_messages_op_check CHECK ((op = ANY (ARRAY[
        'conversation.message'::text,
        'bot.message'::text,
        'bot.job'::text,
        'bot.automation'::text,
        'bot.delegate'::text
    ])));
