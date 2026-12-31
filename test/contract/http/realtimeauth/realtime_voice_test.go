package realtimeauth

import (
	"net/http"
	"strings"
	"testing"
)

func voiceIn(spaceID string) func(message) bool {
	return func(m message) bool { return m.kind() == "voice" && m.text("space_id") == spaceID }
}

func voicePeople(m message, channelID string) []string {
	out := []string{}
	channels, _ := m["channels"].([]any)
	for _, raw := range channels {
		item, _ := raw.(map[string]any)
		if item["channel_id"] != channelID {
			continue
		}
		people, _ := item["people"].([]any)
		for _, person := range people {
			entry, _ := person.(map[string]any)
			id, _ := entry["user_id"].(string)
			out = append(out, id)
		}
	}
	return out
}

func peopleAre(channelID string, want ...string) func(message) bool {
	return func(m message) bool {
		got := voicePeople(m, channelID)
		return m.kind() == "voice" && strings.Join(got, ",") == strings.Join(want, ",")
	}
}

func sorted(a, b string) []string {
	if a < b {
		return []string{a, b}
	}
	return []string{b, a}
}

func TestVoiceChannelsShowWhoIsIn(t *testing.T) {
	r := sharedTrio(t)
	room := channel(t, r.ana, r.shared, "Lounge", true)

	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room})
	r.boS.until(peopleAre(room, r.ana.ID))
	r.boS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room})
	r.anaS.until(peopleAre(room, sorted(r.ana.ID, r.bo.ID)...))

	r.cS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room})
	r.cS.send(map[string]any{"type": "voice.sync", "space_id": r.shared})
	none(t, r.cS.flush(), voiceIn(r.shared), "a stranger saw another Space's voice channels")

	r.anaS.send(map[string]any{"type": "voice", "space_id": "../escape", "channel_id": room})
	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": "bad channel"})
	r.anaS.flush()
	none(t, r.boS.flush(), func(m message) bool { return strings.HasPrefix(m.kind(), "voice.") }, "an invalid voice frame was answered")

	r.anaS.send(map[string]any{"type": "voice.sync", "space_id": r.shared})
	if got, _ := r.anaS.until(voiceIn(r.shared)); len(voicePeople(got, room)) != 2 {
		t.Fatalf("sync %v", got)
	}

	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": ""})
	r.boS.until(peopleAre(room, r.bo.ID))
	_ = r.boS.conn.Close()
	r.anaS.until(peopleAre(room))
}

func TestATextChannelIsNoVoiceRoom(t *testing.T) {
	r := sharedTrio(t)
	text := channel(t, r.ana, r.shared, "plans", false)
	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": text})
	r.anaS.flush()
	none(t, r.boS.flush(), voiceIn(r.shared), "joining a text channel's voice was announced")
}

func TestAFullVoiceChannelTurnsTheNextPersonAway(t *testing.T) {
	t.Setenv("LIVEKIT_URL", "ws://127.0.0.1:1")
	t.Setenv("LIVEKIT_API_KEY", "voice-livekit-key")
	t.Setenv("LIVEKIT_API_SECRET", "voice-livekit-secret-that-is-long-enough")
	r := sharedTrio(t)
	room := channel(t, r.ana, r.shared, "Hall", true)
	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room})
	r.anaS.until(peopleAre(room, r.ana.ID))
	for i := 0; i < 14; i++ {
		guest := r.l.Person("guest" + string(rune('a'+i)))
		inv, err := r.l.Database.TestingInviteToSpace(t.Context(), r.ana.ID, r.shared, guest.Email)
		if err != nil {
			t.Fatalf("invite guest %d: %v", i, err)
		}
		if _, err := r.l.Database.RespondToSpaceInvite(t.Context(), guest.ID, inv.ID, true); err != nil {
			t.Fatalf("accept guest %d: %v", i, err)
		}
		s := r.l.connect(t, guest)
		s.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room})
		s.until(func(m message) bool { return voiceIn(r.shared)(m) && len(voicePeople(m, room)) == i+2 })
	}
	r.boS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room})
	full := r.boS.waitType("voice.full")
	if full.text("channel_id") != room {
		t.Fatalf("full %v", full)
	}
	token := "/v1/calls/space:" + r.shared + ":voice:" + room + "/token"
	r.bo.Do(http.MethodPost, token, nil).Want(http.StatusConflict)
	r.ana.Do(http.MethodPost, token, nil).Want(http.StatusOK)
}
