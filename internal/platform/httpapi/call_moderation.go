package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type callModeration struct {
	Action          string `json:"action"`
	Person          string `json:"person"`
	TargetChannelID string `json:"target_channel_id,omitempty"`
}

func (w *LiveKitRoomWatcher) Moderate(database *db.Database) http.HandlerFunc {
	return w.ModerateWithRealtime(database, nil)
}

func (w *LiveKitRoomWatcher) ModerateWithRealtime(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(rw, r, database)
		if !ok {
			return
		}
		if w == nil {
			writeJSON(rw, http.StatusServiceUnavailable, map[string]string{"code": "calls_unavailable"})
			return
		}
		room, err := url.PathUnescape(chi.URLParam(r, "room"))
		if err != nil {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"code": "invalid_room"})
			return
		}
		var body callModeration
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body); err != nil ||
			body.Person == "" || (body.Action != "mute" && body.Action != "remove" && body.Action != "deafen" && body.Action != "move") {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		destName, err := database.RequireCallModeratorAction(r.Context(), userID, room, body.Person, body.Action, body.TargetChannelID)
		if err != nil {
			writeSpaceError(rw, err)
			return
		}
		switch body.Action {
		case "mute":
			err = w.muteAudio(r.Context(), room, body.Person)
		case "deafen":
			err = w.muteAudio(r.Context(), room, body.Person)
			if err == nil || liveKitRoomMissing(err) {
				err = w.call(r.Context(), "UpdateParticipant", room, map[string]any{
					"room":       room,
					"identity":   body.Person,
					"permission": map[string]any{"can_subscribe": false, "can_publish": false, "can_publish_data": true},
				}, nil)
				if liveKitRoomMissing(err) {
					err = nil
				}
			}
			if err == nil && realtime != nil {
				broadcastRingEvent(realtime, []string{body.Person}, map[string]any{
					"type":     "call.deafened",
					"room":     room,
					"deafened": true,
				})
			}
		case "move":
			err = w.dropFromRoom(r.Context(), room, body.Person)
			if liveKitRoomMissing(err) {
				err = nil
			}
			if err == nil {
				if spaceID, channelID, ok := splitVoiceRoom(room); ok {
					clearVoiceMember(spaceID, channelID, body.Person)
					if realtime != nil {
						broadcastRingEvent(realtime, []string{body.Person}, map[string]any{
							"type":            "call.moved",
							"space_id":        spaceID,
							"from_channel_id": channelID,
							"to_channel_id":   body.TargetChannelID,
							"to_channel_name": destName,
						})
					}
				}
			}
		default:
			err = w.dropFromRoom(r.Context(), room, body.Person)
			if err == nil {
				if spaceID, channelID, ok := splitVoiceRoom(room); ok {
					clearVoiceMember(spaceID, channelID, body.Person)
				}
			}
		}
		if err != nil {
			writeJSON(rw, http.StatusBadGateway, map[string]string{"code": "call_unreachable"})
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	}
}

type liveKitTrack struct {
	SID    string          `json:"sid"`
	Type   json.RawMessage `json:"type"`
	Source json.RawMessage `json:"source"`
	Muted  bool            `json:"muted"`
}

func (t liveKitTrack) audio() bool {
	kind := bytes.TrimSpace(t.Type)
	if len(kind) == 0 || bytes.Equal(kind, []byte(`"AUDIO"`)) || bytes.Equal(kind, []byte(`0`)) {
		return true
	}
	source := bytes.TrimSpace(t.Source)
	return bytes.Equal(source, []byte(`"MICROPHONE"`)) || bytes.Equal(source, []byte(`2`)) ||
		bytes.Equal(source, []byte(`"SCREEN_SHARE_AUDIO"`)) || bytes.Equal(source, []byte(`4`))
}

func (w *LiveKitRoomWatcher) muteAudio(ctx context.Context, room, identity string) error {
	var found struct {
		Tracks []liveKitTrack `json:"tracks"`
	}
	if err := w.call(ctx, "GetParticipant", room,
		map[string]any{"room": room, "identity": identity}, &found); err != nil {
		return err
	}
	for _, track := range found.Tracks {
		if !track.audio() || track.Muted {
			continue
		}
		if err := w.call(ctx, "MutePublishedTrack", room, map[string]any{
			"room": room, "identity": identity, "track_sid": track.SID, "muted": true,
		}, nil); err != nil && !liveKitRoomMissing(err) {
			return err
		}
	}
	return nil
}
