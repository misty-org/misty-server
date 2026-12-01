package realtimeauth

import (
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

func TestVoiceChannelsShowWhoIsInAndRelayKeysOnlyInside(t *testing.T) {
	r := sharedTrio(t)
	room := channel(t, r.ana, r.shared, "Lounge", true)

	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room, "key_id": "ana-key"})
	r.boS.until(peopleAre(room, r.ana.ID))
	r.boS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room, "key_id": "bo-key"})
	r.anaS.until(peopleAre(room, sorted(r.ana.ID, r.bo.ID)...))

	r.cS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room, "key_id": "cy-key"})
	r.cS.send(map[string]any{"type": "voice.sync", "space_id": r.shared})
	none(t, r.cS.flush(), voiceIn(r.shared), "a stranger saw another Space's voice channels")

	r.boS.send(map[string]any{"type": "voice.key_request", "space_id": r.shared, "channel_id": room, "key_id": "bo-key", "public_key": "bo-public"})
	request := r.anaS.waitType("voice.key_request")
	if request.text("from") != r.bo.ID || request.text("public_key") != "bo-public" {
		t.Fatalf("key request %v", request)
	}

	r.anaS.send(map[string]any{"type": "voice.key", "space_id": r.shared, "channel_id": room, "to_user_id": r.bo.ID, "to_key_id": "bo-key", "sealed": "sealed-for-bo"})
	key := r.boS.waitType("voice.key")
	if key.text("from") != r.ana.ID || key.text("sealed") != "sealed-for-bo" {
		t.Fatalf("key %v", key)
	}

	r.cS.send(map[string]any{"type": "voice.key_request", "space_id": r.shared, "channel_id": room, "key_id": "cy-key", "public_key": "cy-public"})
	r.cS.send(map[string]any{"type": "voice.key", "space_id": r.shared, "channel_id": room, "to_user_id": r.bo.ID, "to_key_id": "bo-key", "sealed": "from-cy"})
	r.cS.flush()
	none(t, r.anaS.flush(), func(m message) bool { return m.kind() == "voice.key_request" }, "an outsider's key request was relayed")
	none(t, r.boS.flush(), func(m message) bool { return m.kind() == "voice.key" }, "an outsider's key was relayed")

	r.anaS.send(map[string]any{"type": "voice.key_request", "space_id": r.shared, "channel_id": room, "key_id": "ana-key", "public_key": strings.Repeat("p", 300)})
	r.anaS.send(map[string]any{"type": "voice.key", "space_id": r.shared, "channel_id": room, "to_user_id": r.bo.ID, "to_key_id": "bo key!", "sealed": "x"})
	r.anaS.send(map[string]any{"type": "voice", "space_id": "../escape", "channel_id": room, "key_id": "ana-key"})
	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": "bad channel", "key_id": "ana-key"})
	r.anaS.flush()
	none(t, r.boS.flush(), func(m message) bool { return strings.HasPrefix(m.kind(), "voice.") }, "an invalid voice frame was relayed")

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
	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": text, "key_id": "ana-key"})
	r.anaS.flush()
	none(t, r.boS.flush(), voiceIn(r.shared), "joining a text channel's voice was announced")
}

func TestAFullVoiceChannelTurnsTheNextPersonAway(t *testing.T) {
	r := sharedTrio(t)
	room := channel(t, r.ana, r.shared, "Hall", true)
	r.anaS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room, "key_id": "ana-key"})
	r.anaS.until(peopleAre(room, r.ana.ID))
	for i := 0; i < 7; i++ {
		guest := r.l.Person("guest" + string(rune('a'+i)))
		r.ana.Invite(r.shared, guest)
		s := r.l.connect(t, guest)
		s.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room, "key_id": "k"})
		s.until(func(m message) bool { return voiceIn(r.shared)(m) && len(voicePeople(m, room)) == i+2 })
	}
	r.boS.send(map[string]any{"type": "voice", "space_id": r.shared, "channel_id": room, "key_id": "bo-key"})
	full := r.boS.waitType("voice.full")
	if full.text("channel_id") != room {
		t.Fatalf("full %v", full)
	}
}
