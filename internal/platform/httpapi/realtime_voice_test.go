package api

import (
	"encoding/json"
	"testing"
)

func inVoice(s *RealtimeService, client *RealtimeClient, spaceID, channelID string) {
	s.Mu.Lock()
	client.voiceSpaceID, client.voiceChannelID = spaceID, channelID
	s.Mu.Unlock()
}

func received(t *testing.T, client *RealtimeClient) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	for {
		select {
		case payload := <-client.Send:
			var message map[string]any
			if err := json.Unmarshal(payload, &message); err != nil {
				t.Fatalf("not JSON: %s", payload)
			}
			out = append(out, message)
		default:
			return out
		}
	}
}

func TestVoiceChannelHoldsEightPeople(t *testing.T) {
	s := NewRealtimeService(nil, "")
	room := voiceRoom("spc_1", "cnv_general")
	for index := 0; index < maxVoicePeople; index++ {
		user := string(rune('a' + index))
		inVoice(s, testRealtimeClient(s, user, 4), "spc_1", "cnv_general")
	}
	inVoice(s, testRealtimeClient(s, "a", 4), "spc_1", "cnv_general")
	inVoice(s, testRealtimeClient(s, "z", 4), "spc_1", "cnv_other")
	inVoice(s, testRealtimeClient(s, "y", 4), "spc_2", "cnv_general")

	if !s.VoiceRoomFull(room, "ninth") {
		t.Fatal("a ninth person got into a voice channel of eight")
	}
	if s.VoiceRoomFull(room, "a") {
		t.Fatal("someone already in the channel was refused")
	}
	if s.VoiceRoomFull(voiceRoom("spc_1", "cnv_other"), "ninth") {
		t.Fatal("a channel of one was full")
	}
	if s.VoiceRoomFull("other:spc_1", "ninth") {
		t.Fatal("a room that is no voice channel was refused here")
	}
}

func TestVoiceRoomNamesParseOnlyWhole(t *testing.T) {
	cases := []struct {
		room           string
		space, channel string
		ok             bool
	}{
		{"space:spc_1:voice:cnv_2", "spc_1", "cnv_2", true},
		{"other:spc_1", "", "", false},
		{"space:spc_1", "", "", false},
		{"space::voice:cnv_2", "", "", false},
		{"space:spc 1:voice:cnv_2", "spc 1", "cnv_2", false},
		{"space:spc_1:voice:", "spc_1", "", false},
	}
	for _, c := range cases {
		space, channel, ok := splitVoiceRoom(c.room)
		if ok != c.ok || (ok && (space != c.space || channel != c.channel)) {
			t.Errorf("splitVoiceRoom(%q) = (%q, %q, %v), want (%q, %q, %v)", c.room, space, channel, ok, c.space, c.channel, c.ok)
		}
	}
}

func TestVoiceMessagesAreRecognisedAndChecked(t *testing.T) {
	s := NewRealtimeService(nil, "")
	client := testRealtimeClient(s, "a", 4)
	if s.handleVoiceMessage(client, []byte(`{"type":"typing"}`)) {
		t.Fatal("a typing message was taken as a voice one")
	}
	if !s.handleVoiceMessage(client, []byte(`{"type":"voice.sync","space_id":"../x"}`)) {
		t.Fatal("a voice message was left for others")
	}
	if got := received(t, client); len(got) != 0 {
		t.Fatalf("a bad Space id was answered: %v", got)
	}
}
