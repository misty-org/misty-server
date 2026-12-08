package db

import (
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestTalkResourceAudiencesAreSpaceOrOneConversation(t *testing.T) {
	cases := []struct {
		kind, conversation string
		want               SpaceResourceAudience
		err                error
	}{
		{"", "", SpaceResourceAudience{Kind: SpaceAudienceSpace}, nil},
		{" space ", "", SpaceResourceAudience{Kind: SpaceAudienceSpace}, nil},
		{"space", "space_conversation_x", SpaceResourceAudience{}, ErrSpaceInvalid},
		{"conversation", " space_conversation_x ", SpaceResourceAudience{Kind: SpaceAudienceConversation, ConversationID: "space_conversation_x"}, nil},
		{"conversation", " ", SpaceResourceAudience{}, ErrSpaceInvalid},
		{"channel", "space_conversation_x", SpaceResourceAudience{}, ErrSpaceInvalid},
	}
	for _, c := range cases {
		got, err := NormalizeResourceAudience(c.kind, c.conversation)
		if got != c.want || !errors.Is(err, c.err) {
			t.Fatalf("NormalizeResourceAudience(%q, %q) = %#v, %v; want %#v, %v", c.kind, c.conversation, got, err, c.want, c.err)
		}
	}
}
