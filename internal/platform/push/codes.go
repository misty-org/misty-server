package push

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type Code string

const (
	NewSignIn           Code = "security.new_sign_in"
	SessionRevoked      Code = "security.session_revoked"
	SecondFactorChanged Code = "security.second_factor_changed"
	Sync                Code = "sync"
	Read                Code = "read"
	Chat                Code = db.PushCodeChat
	Agents              Code = db.PushCodeAgents
	Tasks               Code = db.PushCodeTasks
	SharedWaiting       Code = db.PushCodeSharedWaiting
	CommentMention      Code = db.PushCodeCommentMention
)

const (
	Version     = 1
	titleChars  = 120
	whoChars    = 80
	maxIDLength = 128
	maxBody     = 3072
)

var ErrInvalidNotice = errors.New("push notice invalid")

var Codes = []Code{NewSignIn, SessionRevoked, SecondFactorChanged, Sync, Read, Chat, Agents, Tasks, SharedWaiting, CommentMention}

type Notice struct {
	V       int    `json:"v"`
	Code    Code   `json:"code"`
	Route   string `json:"route"`
	Space   string `json:"space"`
	Channel string `json:"channel"`
	Thread  string `json:"thread"`
	Title   string `json:"title,omitempty"`
	Who     string `json:"who,omitempty"`
	At      int64  `json:"at"`
	// What a chat's, the agents' or the tasks' notice says. It is worked out as the notice is sent, and never waits in the outbox.
	Messages     int    `json:"messages,omitempty"`
	Mentions     int    `json:"mentions,omitempty"`
	NeedsYou     int    `json:"needs_you,omitempty"`
	Finished     int    `json:"finished,omitempty"`
	Conversation string `json:"conversation,omitempty"`
	// Turn, Request and Ask let the phone answer on the notice itself: which run, which request, and of what kind.
	Turn     string `json:"turn,omitempty"`
	Request  string `json:"request,omitempty"`
	Ask      string `json:"ask,omitempty"`
	Assigned int    `json:"assigned,omitempty"`
	Comments int    `json:"comments,omitempty"`
	Due      int    `json:"due,omitempty"`
	Task     string `json:"task,omitempty"`
	Badge    int    `json:"badge,omitempty"`
	Quiet    bool   `json:"quiet,omitempty"`
}

type Fields struct {
	Space, Channel, Thread string
	Title, Who             string
	At                     time.Time
}

type delivery int

const (
	deliverAlert delivery = iota
	deliverSilent
)

type codeSpec struct {
	kinds    []string
	collapse string
	expiry   time.Duration
	place    place
}

type place int

const (
	noPlace place = iota
	channelPlace
	anyPlace
)

var codeSpecs = map[Code]codeSpec{
	NewSignIn:           {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "security.new_sign_in", expiry: 24 * time.Hour, place: noPlace},
	SessionRevoked:      {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "security.session_revoked", expiry: 24 * time.Hour, place: noPlace},
	SecondFactorChanged: {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "security.second_factor_changed", expiry: 24 * time.Hour, place: noPlace},
	Sync:                {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "sync", expiry: 15 * time.Minute, place: anyPlace},
	Read:                {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "read", expiry: time.Hour, place: channelPlace},
	Chat:                {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "chat", expiry: 24 * time.Hour, place: channelPlace},
	Agents:              {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: db.PushCodeAgents, expiry: 12 * time.Hour, place: noPlace},
	Tasks:               {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: db.PushCodeTasks, expiry: 12 * time.Hour, place: noPlace},
	SharedWaiting:       {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: db.PushCodeSharedWaiting, expiry: 12 * time.Hour, place: anyPlace},
	CommentMention:      {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: db.PushCodeCommentMention, expiry: 24 * time.Hour, place: anyPlace},
}

func New(code Code, fields Fields) (Notice, error) {
	spec, ok := codeSpecs[code]
	if !ok {
		return Notice{}, ErrInvalidNotice
	}
	at := fields.At
	if at.IsZero() {
		at = time.Now()
	}
	notice := Notice{
		V: Version, Code: code,
		Space: strings.TrimSpace(fields.Space), Channel: strings.TrimSpace(fields.Channel), Thread: strings.TrimSpace(fields.Thread),
		Title: clip(fields.Title, titleChars), Who: clip(fields.Who, whoChars),
		At: at.UnixMilli(),
	}
	for _, id := range []string{notice.Space, notice.Channel, notice.Thread} {
		if !cleanID(id) {
			return Notice{}, ErrInvalidNotice
		}
	}
	switch spec.place {
	case channelPlace:
		if notice.Space == "" || notice.Channel == "" {
			return Notice{}, ErrInvalidNotice
		}
	case noPlace:
		if notice.Space != "" || notice.Channel != "" || notice.Thread != "" {
			return Notice{}, ErrInvalidNotice
		}
	}
	if notice.Thread != "" && notice.Channel == "" || notice.Channel != "" && notice.Space == "" {
		return Notice{}, ErrInvalidNotice
	}
	notice.Route = Route(notice.Space, notice.Channel, notice.Thread)
	return notice, nil
}

func Route(space, channel, thread string) string {
	if space == "" {
		return ""
	}
	route := "space/" + space
	if channel != "" {
		route += "/c/" + channel
		if thread != "" {
			route += "/t/" + thread
		}
	}
	return route
}

func cleanID(id string) bool {
	if len(id) > maxIDLength || !utf8.ValidString(id) {
		return false
	}
	return !strings.ContainsAny(id, "/?#% \t\r\n")
}

func clip(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "")), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}

func ParseNotice(raw []byte) (Notice, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var notice Notice
	if err := decoder.Decode(&notice); err != nil || decoder.More() {
		return Notice{}, ErrInvalidNotice
	}
	again, err := New(notice.Code, Fields{Space: notice.Space, Channel: notice.Channel, Thread: notice.Thread,
		Title: notice.Title, Who: notice.Who, At: time.UnixMilli(notice.At)})
	if err != nil || notice.V != Version || again != notice {
		return Notice{}, ErrInvalidNotice
	}
	return notice, nil
}

func (n Notice) MarshalJSON() ([]byte, error) {
	type plain Notice
	body, err := json.Marshal(plain(n))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, ErrInvalidNotice
	}
	return body, nil
}

func (n Notice) PushCode() string { return string(n.Code) }

func (n Notice) PushCollapse() string {
	spec := codeSpecs[n.Code]
	switch spec.place {
	case channelPlace:
		return spec.collapse + ":" + n.Space + "/" + n.Channel
	case anyPlace:
		return spec.collapse + ":" + n.Route
	}
	return spec.collapse
}

func (n Notice) PushKinds() []string {
	return append([]string(nil), codeSpecs[n.Code].kinds...)
}

func (n Notice) PushExpiry() time.Duration { return codeSpecs[n.Code].expiry }

func (n Notice) delivery() delivery {
	switch n.Code {
	case Sync, Read:
		return deliverSilent
	}
	return deliverAlert
}

func (n Notice) alert() (title, body string) {
	switch n.Code {
	case NewSignIn:
		return "New sign-in to your account", n.Who
	case SessionRevoked:
		return "A session was signed out", n.Who
	case SecondFactorChanged:
		return "Two-factor sign-in changed", ""
	case Chat:
		return n.Title, chatWords(n.Messages, n.Mentions, n.Who)
	case Agents:
		return agentWords(n.NeedsYou, n.Finished)
	case Tasks:
		return taskWords(n.Assigned, n.Mentions, n.Comments, n.Due)
	case SharedWaiting:
		if n.Title != "" {
			return "A teammate's agent is waiting", n.Title
		}
		return "A teammate's agent is waiting", ""
	case CommentMention:
		if n.Who != "" && n.Title != "" {
			return n.Who + " mentioned you in " + n.Title, ""
		}
		if n.Who != "" {
			return n.Who + " mentioned you in a comment", ""
		}
		return "You were mentioned in a comment", ""
	}
	return "Misty", ""
}
