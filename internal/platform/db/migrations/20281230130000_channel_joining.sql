-- +goose Up
-- Existing space_conversation_members rows stay untouched so nobody loses a channel.
-- New members no longer auto-join every open channel; they start in the main channel
-- (which has no row of its own) and join open channels explicitly or via invite/onboarding.
DROP TRIGGER IF EXISTS space_members_join_group_chats ON public.space_members;

-- +goose Down
CREATE TRIGGER space_members_join_group_chats
  AFTER INSERT ON public.space_members
  FOR EACH ROW EXECUTE FUNCTION public.misty_space_member_joins_group_chats();
