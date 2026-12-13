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
	TurnRunning         Code = "turn.running"
	TurnWaiting         Code = "turn.waiting"
	TurnFinished        Code = "turn.finished"
	TurnStopped         Code = "turn.stopped"
	QueueReady          Code = "queue.ready"
	NewSignIn           Code = "security.new_sign_in"
	SessionRevoked      Code = "security.session_revoked"
	SecondFactorChanged Code = "security.second_factor_changed"
	Sync                Code = "sync"
	Read                Code = "read"
	Mention             Code = "mention"
	Direct              Code = "direct"
)

const (
	Version     = 1
	agentChars  = 80
	titleChars  = 120
	whoChars    = 80
	doingChars  = 120
	maxIDLength = 128
	maxBody     = 3072
)

var ErrInvalidNotice = errors.New("push notice invalid")

var Codes = []Code{TurnRunning, TurnWaiting, TurnFinished, TurnStopped, QueueReady, NewSignIn, SessionRevoked,
	SecondFactorChanged, Sync, Read, Mention, Direct}

type Notice struct {
	V       int    `json:"v"`
	Code    Code   `json:"code"`
	Route   string `json:"route"`
	Space   string `json:"space"`
	Channel string `json:"channel"`
	Thread  string `json:"thread"`
	Agent   string `json:"agent,omitempty"`
	Title   string `json:"title,omitempty"`
	Who     string `json:"who,omitempty"`
	Doing   string `json:"doing,omitempty"`
	At      int64  `json:"at"`
}

type Fields struct {
	Space, Channel, Thread string
	Agent, Title, Who      string
	Doing                  string
	At                     time.Time
}

type delivery int

const (
	deliverAlert delivery = iota
	deliverSilent
	deliverActivity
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
	threadPlace
	channelPlace
	anyPlace
)

var codeSpecs = map[Code]codeSpec{
	TurnRunning:         {kinds: []string{db.PushKindAPNsActivity, db.PushKindAPNsStart, db.PushKindWebPush}, collapse: "turn", expiry: 8 * time.Hour, place: threadPlace},
	TurnWaiting:         {kinds: []string{db.PushKindAPNs, db.PushKindAPNsActivity, db.PushKindWebPush}, collapse: "turn", expiry: 8 * time.Hour, place: threadPlace},
	TurnFinished:        {kinds: []string{db.PushKindAPNs, db.PushKindAPNsActivity, db.PushKindWebPush}, collapse: "turn", expiry: time.Hour, place: threadPlace},
	TurnStopped:         {kinds: []string{db.PushKindAPNs, db.PushKindAPNsActivity, db.PushKindWebPush}, collapse: "turn", expiry: time.Hour, place: threadPlace},
	QueueReady:          {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "queue", expiry: 24 * time.Hour, place: threadPlace},
	NewSignIn:           {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "security.new_sign_in", expiry: 24 * time.Hour, place: noPlace},
	SessionRevoked:      {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "security.session_revoked", expiry: 24 * time.Hour, place: noPlace},
	SecondFactorChanged: {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "security.second_factor_changed", expiry: 24 * time.Hour, place: noPlace},
	Sync:                {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "sync", expiry: 15 * time.Minute, place: anyPlace},
	Read:                {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "read", expiry: time.Hour, place: channelPlace},
	Mention:             {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "mention", expiry: 24 * time.Hour, place: channelPlace},
	Direct:              {kinds: []string{db.PushKindAPNs, db.PushKindWebPush}, collapse: "direct", expiry: 24 * time.Hour, place: channelPlace},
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
		Agent: clip(fields.Agent, agentChars), Title: clip(fields.Title, titleChars), Who: clip(fields.Who, whoChars),
		Doing: clip(fields.Doing, doingChars), At: at.UnixMilli(),
	}
	for _, id := range []string{notice.Space, notice.Channel, notice.Thread} {
		if !cleanID(id) {
			return Notice{}, ErrInvalidNotice
		}
	}
	switch spec.place {
	case threadPlace:
		if notice.Space == "" || notice.Channel == "" || notice.Thread == "" {
			return Notice{}, ErrInvalidNotice
		}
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
	again, err := New(notice.Code, Fields{Space: notice.Space, Channel: notice.Channel, Thread: notice.Thread, Agent: notice.Agent,
		Title: notice.Title, Who: notice.Who, Doing: notice.Doing, At: time.UnixMilli(notice.At)})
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

func (n Notice) PushCode() string   { return string(n.Code) }
func (n Notice) PushThread() string { return n.Thread }

func (n Notice) PushCollapse() string {
	spec := codeSpecs[n.Code]
	switch spec.place {
	case threadPlace:
		return spec.collapse + ":" + n.Thread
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

func (n Notice) delivery(kind string) delivery {
	switch kind {
	case db.PushKindAPNsActivity, db.PushKindAPNsStart:
		return deliverActivity
	}
	switch n.Code {
	case Sync, Read, TurnRunning:
		return deliverSilent
	}
	return deliverAlert
}

func (n Notice) agentName() string {
	if n.Agent != "" {
		return n.Agent
	}
	return "Your agent"
}

func (n Notice) alert() (title, body string) {
	switch n.Code {
	case TurnWaiting:
		return n.agentName() + " is waiting for you", n.Title
	case TurnFinished:
		return n.agentName() + " finished", n.Title
	case TurnStopped:
		return n.agentName() + " stopped", n.Title
	case TurnRunning:
		return n.agentName() + " is working", n.Title
	case QueueReady:
		return "Your message is ready to run", n.Title
	case NewSignIn:
		return "New sign-in to your account", n.Who
	case SessionRevoked:
		return "A session was signed out", n.Who
	case SecondFactorChanged:
		return "Two-factor sign-in changed", ""
	case Mention:
		if n.Title != "" {
			return n.whoName() + " mentioned you in #" + n.Title, ""
		}
		return n.whoName() + " mentioned you", ""
	case Direct:
		return n.whoName() + " sent you a message", ""
	}
	return "Misty", ""
}

func (n Notice) whoName() string {
	if n.Who != "" {
		return n.Who
	}
	return "Someone"
}

func (n Notice) interruption() string {
	switch n.Code {
	case TurnWaiting:
		return "time-sensitive"
	case TurnFinished, TurnStopped:
		return "passive"
	}
	return "active"
}
