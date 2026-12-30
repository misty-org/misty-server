package db

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	// AccountTopicSharedBuildChat notifies only the owner and chosen viewers of a shared Build chat.
	// Never emitted on space_events so unchosen Space members learn nothing about it.
	AccountTopicSharedBuildChat = "shared_build_chat"

	maxSharedBuildChatViewers = 100
	sharedBuildChatPageSize   = 30
)

var (
	ErrSharedBuildChatForbidden = errors.New("bot, helper, and page chats cannot be shared")
	ErrSharedBuildChatInvalid   = errors.New("invalid shared build chat request")
	ErrSharedBuildChatNotFound  = errors.New("shared build chat not found")

	sharedBuildOutsideEllipsisRe = regexp.MustCompile(`(?:…|\.\.\.)/[^\s"'` + "`" + `<>()\[\]{},;|]*`)
	sharedBuildLocalPathRe       = regexp.MustCompile(`(^|[^\w.~-])(?:~/|/(?:Users|home|root|private|var|tmp|opt|Volumes|mnt|media|etc)/|[A-Za-z]:\\)[^\s"'` + "`" + `<>()\[\]{},;|]*`)
	sharedBuildPEMBlockRe        = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)

	sharedBuildFileFields = map[string]bool{
		"path":          true,
		"file_path":     true,
		"filePath":      true,
		"notebook_path": true,
		"target_file":   true,
		"absolute_path": true,
		"file":          true,
		"filename":      true,
	}

	sharedBuildStrippedKeys = map[string]bool{
		"device_id":        true,
		"deviceId":         true,
		"taint_private":    true,
		"taintPrivate":     true,
		"taint_outside":    true,
		"taintOutside":     true,
		"taint_sources":    true,
		"taintSources":     true,
		"taint_signature":  true,
		"taintSignature":   true,
		"job_id":           true,
		"jobId":            true,
		"bot_id":           true,
		"botId":            true,
		"cwd":              true,
		"folder":           true,
		"workspace_id":     true,
		"workspaceId":      true,
		"folder_path":      true,
		"folderPath":       true,
		"checkout_path":    true,
		"checkoutPath":     true,
		"host_device_id":   true,
		"hostDeviceId":     true,
		"host_device_name": true,
		"hostDeviceName":   true,
	}
)

// SharedBuildChatViewer is one chosen person of a shared Build chat.
type SharedBuildChatViewer struct {
	UserID        string `json:"user_id"`
	Name          string `json:"name"`
	Username      string `json:"username"`
	AvatarVersion int64  `json:"avatar_version"`
	// "read", or "work" while the chat runs on a computer of its own.
	Level string `json:"level,omitempty"`
	// When the owner handed them the chat, to carry on with in a copy of their own.
	HandedAt *time.Time `json:"handed_at,omitempty"`
}

// BuildChatShareState is the owner's view of who a Build chat is shared with.
type BuildChatShareState struct {
	SessionID string                  `json:"session_id"`
	Shared    bool                    `json:"shared"`
	SpaceID   string                  `json:"space_id,omitempty"`
	SpaceName string                  `json:"space_name,omitempty"`
	Viewers   []SharedBuildChatViewer `json:"viewers"`
	// The chat runs on a computer of its own, so people can be let in to work.
	InMachine bool       `json:"in_machine"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// SharedBuildChatSummary is viewer-facing metadata for a read-only Build chat shared with them.
// Contains no local folder paths, device IDs, or workspace IDs.
type SharedBuildChatSummary struct {
	SessionID          string    `json:"session_id"`
	SpaceID            string    `json:"space_id"`
	SpaceName          string    `json:"space_name"`
	OwnerUserID        string    `json:"owner_user_id"`
	OwnerName          string    `json:"owner_name"`
	OwnerAvatarVersion int64     `json:"owner_avatar_version"`
	Title              string    `json:"title"`
	EngineID           string    `json:"engine_id"`
	Status             string    `json:"status"`
	UpdatedAt          time.Time `json:"updated_at"`
	SharedAt           time.Time `json:"shared_at"`
	// What this person may do: "read" or "work".
	Level     string `json:"level"`
	InMachine bool   `json:"in_machine"`
	// When its owner handed it to this person, to carry on with in a copy of their own.
	HandedAt *time.Time `json:"handed_at,omitempty"`
}

// SharedBuildChatTurn is a single strictly sanitized turn shown to a read-only viewer.
type SharedBuildChatTurn struct {
	ID        string          `json:"id"`
	State     string          `json:"state"`
	Document  json.RawMessage `json:"document"`
	Change    int64           `json:"change"`
	StartedAt time.Time       `json:"started_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// SharedBuildChatTurnPage is returned to read-only viewers for a shared Build chat.
type SharedBuildChatTurnPage struct {
	Chat    SharedBuildChatSummary `json:"chat"`
	Turns   []SharedBuildChatTurn  `json:"turns"`
	HasMore bool                   `json:"has_more"`
}

func sanitizeSharedBuildString(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	s = sharedBuildPEMBlockRe.ReplaceAllString(s, "[redacted]")
	s = sharedBuildOutsideEllipsisRe.ReplaceAllString(s, "[path]")
	s = sharedBuildLocalPathRe.ReplaceAllString(s, "${1}[path]")
	for _, pat := range answerSecretPatterns {
		s = pat.ReplaceAllString(s, "[redacted]")
	}
	return s
}

func sanitizeSharedBuildValue(v any) any {
	switch typed := v.(type) {
	case string:
		return sanitizeSharedBuildString(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = sanitizeSharedBuildValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			if sharedBuildStrippedKeys[k] {
				continue
			}
			if sharedBuildFileFields[k] {
				if s, ok := val.(string); ok {
					trimmed := strings.TrimSpace(s)
					if strings.HasPrefix(trimmed, "…/") || strings.HasPrefix(trimmed, ".../") {
						out[sanitizeSharedBuildString(k)] = "[path]"
						continue
					}
				}
			}
			out[sanitizeSharedBuildString(k)] = sanitizeSharedBuildValue(val)
		}
		return out
	default:
		return v
	}
}

// SanitizeSharedBuildTurnDocument applies strict shared-workspace cleaning to a Build turn document:
// strips `…/<filename>` outside file names, local absolute/home paths, known secrets, and sensitive metadata keys.
func SanitizeSharedBuildTurnDocument(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return json.RawMessage(`{}`)
	}
	cleaned := sanitizeSharedBuildValue(decoded)
	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(encoded)
}

func hasNonShareablePrefix(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(lower, "page:") ||
		strings.HasPrefix(lower, "bot:") ||
		strings.HasPrefix(lower, "helper:") ||
		strings.HasPrefix(lower, "bconv_") ||
		strings.HasPrefix(lower, "shared-turn-")
}

func startedByForbidsShare(raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return false
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return true
	}
	if len(parsed) == 0 {
		return false
	}
	if kind, _ := parsed["kind"].(string); kind != "" {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "helper", "subagent", "bot":
			return true
		}
	}
	for _, key := range []string{"bot_id", "conversation_id", "run_id", "parent_conversation_id"} {
		if val, _ := parsed[key].(string); strings.TrimSpace(val) != "" {
			return true
		}
	}
	return false
}
