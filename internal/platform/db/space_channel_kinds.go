package db

import (
	"strings"

	"github.com/misty-org/misty-server/internal/spaces"
)

const (
	ChannelKindText  = "text"
	ChannelKindVoice = "voice"
	ChannelKindForum = "forum"

	ChannelAudienceSpace  = spaces.AudienceSpace
	ChannelAudienceDirect = spaces.AudienceDirect
	ChannelAudienceGroup  = "group"
)

func rolesApply(audience string) bool { return audience == ChannelAudienceSpace }

func NormalizeChannelKind(kind string) (string, error) {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return ChannelKindText, nil
	}
	if kind != ChannelKindText && kind != ChannelKindVoice && kind != ChannelKindForum {
		return "", ErrSpaceInvalid
	}
	return kind, nil
}

func NormalizeChannelAudience(audience string) (string, error) {
	switch audience = strings.TrimSpace(audience); audience {
	case "":
		return ChannelAudienceSpace, nil
	case ChannelAudienceSpace, ChannelAudienceDirect, ChannelAudienceGroup:
		return audience, nil
	}
	return "", ErrSpaceInvalid
}
