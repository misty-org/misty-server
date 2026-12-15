package api

import (
	"context"
	"encoding/json"
	"github.com/misty-org/misty-server/internal/platform/config"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func callAgentEnabled() bool {
	return config.Getenv("MISTY_CALL_AGENTS") == "1" && config.Getenv("MISTY_AGENT_ENVIRONMENTS") == "1"
}

func forgetVoiceRoster(ctx context.Context, event liveKitEvent) error {
	if !callAgentEnabled() || event.Room == nil {
		return nil
	}
	switch event.Event {
	case "participant_joined", "participant_left", "participant_connection_aborted", "room_finished", "room_started":
		if access, ok := callAccess().(interface {
			ForgetVoiceRoster(context.Context, string) error
		}); ok {
			return access.ForgetVoiceRoster(ctx, event.Room.Name)
		}
	}
	return nil
}

func (w *LiveKitRoomWatcher) voiceRoster(ctx context.Context, room, user string) (map[string]string, error) {
	check, cancel := context.WithTimeout(ctx, callRoomCheckTimeout)
	defer cancel()
	var found struct {
		Participants []liveKitParticipant `json:"participants"`
	}
	if err := w.call(check, "ListParticipants", room, map[string]string{"room": room}, &found); err != nil {
		return nil, err
	}
	roster := map[string]string{}
	for _, p := range found.Participants {
		if p.Identity == "" || p.SID == "" || roster[p.Identity] != "" {
			return nil, db.ErrSpaceForbidden
		}
		roster[p.Identity] = p.SID
	}
	if roster[user] == "" {
		return nil, db.ErrSpaceForbidden
	}
	return roster, nil
}

type voiceAgentRequest struct {
	Channel    string `json:"channel"`
	Generation string `json:"generation"`
	Thread     string `json:"thread_id"`
	Revision   int64  `json:"revision"`
	Purpose    string `json:"purpose"`
	Allow      *bool  `json:"allow"`
	Text       string `json:"text"`
	Device     string `json:"target_device_id"`
	Nonce      string `json:"client_nonce"`
}

func (req voiceAgentRequest) valid(action string) bool {
	if req.Channel == "" {
		return false
	}
	empty := req.Text == "" && req.Device == "" && req.Nonce == ""
	if action == "review" {
		return req.Generation == "" && req.Thread == "" && req.Revision == 0 && req.Purpose == "" && req.Allow == nil && empty
	}
	if req.Generation == "" || req.Thread == "" || req.Revision < 1 {
		return false
	}
	if action == "consent" {
		return req.Purpose == "notes" && req.Allow != nil && empty
	}
	return action == "address" && (req.Purpose == "question" || req.Purpose == "notes") && req.Allow == nil && strings.TrimSpace(req.Text) != "" && len(req.Text) <= 4096 && req.Device != "" && req.Nonce != ""
}

func (s *SocialService) voiceEnvironment(ctx context.Context, user, space, channel string) (db.AgentEnvironment, error) {
	threads, err := s.database.AgentThreads(ctx, user, space, channel)
	if err != nil {
		return db.AgentEnvironment{}, err
	}
	for _, t := range threads {
		if t.Main && !t.Importing {
			return s.database.ThreadEnvironment(ctx, user, space, channel, t.ID, nil)
		}
	}
	return db.AgentEnvironment{}, db.ErrSpaceNotFound
}

// An address is a single text turn, never a bot joining or listening to a
// room. Run authority remains with the verified sender on their own host.
func (s *SocialService) CallAgent(rooms *LiveKitRoomWatcher, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !callAgentEnabled() || rooms == nil {
			http.NotFound(w, r)
			return
		}
		user, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		room, err := url.PathUnescape(chi.URLParam(r, "room"))
		space, _, valid := splitVoiceRoom(room)
		var req voiceAgentRequest
		if decodeJSONUpTo(w, r, &req, 16<<10) != nil {
			return
		}
		if err != nil || !valid || !req.valid(action) {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		ctx := r.Context()
		grant, err := s.database.CallGrant(ctx, user, room)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if !grant.Join || (action == "address" && !grant.Speak) {
			writeSpaceError(w, db.ErrSpaceForbidden)
			return
		}
		env, err := s.voiceEnvironment(ctx, user, space, req.Channel)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if env.State != "enforced" || env.OwnerKind != "space" {
			writeSpaceError(w, db.ErrSpaceForbidden)
			return
		}
		if action != "review" && (req.Thread != env.ThreadID || req.Revision != env.Revision) {
			writeAgentThreadError(w, db.ErrAgentRequestStale)
			return
		}
		ready, err := s.database.ReadyVoiceHosts(ctx, user, env.Engine)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		target := false
		for _, d := range ready {
			target = target || d.ID == req.Device
		}
		var sender string
		if action == "address" {
			if sender, ok = sessionDevice(w, r, s.database, user); !ok {
				return
			}
			if !target {
				writeAgentThreadError(w, db.ErrAgentRequestStale)
				return
			}
		}
		roster, err := rooms.voiceRoster(ctx, room, user)
		if err != nil {
			writeSpaceError(w, db.ErrSpaceForbidden)
			return
		}
		v := db.VoiceAddress{Room: room, Roster: roster, Notes: req.Purpose == "notes"}
		review, err := s.database.ReviewVoiceAddress(ctx, user, v, env, nil)
		if err != nil {
			writeAgentThreadError(w, err)
			return
		}
		if action != "review" && review.Generation != req.Generation {
			writeAgentThreadError(w, db.ErrAgentRequestStale)
			return
		}
		v.Generation = review.Generation
		if action == "consent" {
			review, err = s.database.ReviewVoiceAddress(ctx, user, v, env, req.Allow)
			if err != nil {
				writeAgentThreadError(w, err)
				return
			}
		}
		if action != "address" {
			writeJSON(w, http.StatusOK, map[string]any{"review": review, "devices": ready})
			return
		}
		text := strings.TrimSpace(req.Text)
		if v.Notes {
			text = "Shared call notes\n" + text
		}
		body, _ := json.Marshal(map[string]any{"v": 1, "text": text})
		threads := NewAgentThreadService(s.database, s.realtime, nil)
		sent, err := s.database.SendAgentThreadMessage(ctx, user, space, req.Channel, req.Thread,
			db.AgentSend{Voice: &v, HostOnly: true, Target: req.Device, SenderDevice: sender, ClientNonce: req.Nonce, Body: body, EnvironmentRevision: req.Revision}, threads.connections())
		threads.writeSent(w, req.Thread, "", sent, err)
	}
}
