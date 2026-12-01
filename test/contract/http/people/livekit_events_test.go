package people

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestLiveKitEventsMustBeSignedByLiveKit(t *testing.T) {
	s, _ := startWithLiveKit(t)
	sender := s.Anonymous()
	body, _ := json.Marshal(map[string]any{"event": "room_started", "room": map[string]string{"name": "dm:x", "sid": "RM_1"}})
	sender.Do(http.MethodPost, "/v1/calls/livekit-events", body).Want(http.StatusUnauthorized)
	sender.Do(http.MethodPost, "/v1/calls/livekit-events", body, signedEvent(t, body, "some-other-secret")).Want(http.StatusUnauthorized)
	sender.Do(http.MethodPost, "/v1/calls/livekit-events", body, signedEvent(t, []byte("another body"), liveKitSecret)).Want(http.StatusUnauthorized)
	sender.Do(http.MethodPost, "/v1/calls/livekit-events", body, signedEvent(t, body, liveKitSecret)).Want(http.StatusOK)
	broken := []byte("{not json")
	sender.Do(http.MethodPost, "/v1/calls/livekit-events", broken, signedEvent(t, broken, liveKitSecret)).Want(http.StatusBadRequest)
}

func TestSomeoneWhoJoinsARoomTheyMayNotBeInIsRemoved(t *testing.T) {
	s, fake := startWithLiveKit(t)
	owner, member, stranger := s.Person("owner"), s.Person("member"), s.Person("stranger")
	space := owner.Space("Harbor")
	owner.Invite(space, member)
	room := voiceChannel(t, owner, space)
	fake.put(room, member.ID, stranger.ID)
	sender := s.Anonymous()
	send := func(event, identity string) {
		body, _ := json.Marshal(map[string]any{"event": event, "room": map[string]string{"name": room, "sid": "RM_1"},
			"participant": map[string]string{"sid": "PA_" + identity, "identity": identity}})
		sender.Do(http.MethodPost, "/v1/calls/livekit-events", body, signedEvent(t, body, liveKitSecret)).Want(http.StatusOK)
	}
	send("participant_joined", stranger.ID)
	fake.waitFor("RemoveParticipant " + room + " " + stranger.ID)
	if !fake.saw("UpdateParticipant " + room + " " + stranger.ID) {
		t.Fatal("the removed person was not told why")
	}
	send("participant_joined", member.ID)
	send("participant_left", member.ID)
	send("participant_connection_aborted", stranger.ID)
	send("track_published", member.ID)
	send("room_finished", member.ID)
	if fake.saw("RemoveParticipant " + room + " " + member.ID) {
		t.Fatal("a member was removed from their own channel's call")
	}
}

func TestTheRoomWatcherLearnsOfRoomsItMissedOrMiscounted(t *testing.T) {
	s, fake := startWithLiveKit(t)
	fake.put("dm:missed", "ana", "ben")
	fake.put("dm:heard", "ana", "ben")
	body, _ := json.Marshal(map[string]any{"event": "participant_joined", "room": map[string]string{"name": "dm:heard", "sid": "RM_dm:heard"},
		"participant": map[string]string{"sid": "PA_ana", "identity": "ana"}})
	s.Anonymous().Do(http.MethodPost, "/v1/calls/livekit-events", body, signedEvent(t, body, liveKitSecret)).Want(http.StatusOK)
	if err := s.LiveKitRooms.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !fake.saw("ListParticipants dm:missed") {
		t.Fatal("a room the watcher never heard of was not read")
	}
	if fake.saw("ListParticipants dm:heard") {
		t.Fatal("one miscount was enough to reread a room")
	}
	if err := s.LiveKitRooms.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !fake.saw("ListParticipants dm:heard") {
		t.Fatal("a room miscounted twice was not reread")
	}
	fake.server.Close()
	if err := s.LiveKitRooms.Sweep(context.Background()); err == nil {
		t.Fatal("a sweep LiveKit never answered reported no error")
	}
}

func TestUnfriendingEndsTheCallTheyAreBothIn(t *testing.T) {
	s, fake := startWithLiveKit(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	befriend(t, ana, cai)
	pair := openDirect(t, ana, ben)
	fake.put("dm:"+pair.ID, ana.ID, ben.ID)
	fake.put("dm:only-ana", ana.ID)
	ana.Do(http.MethodDelete, "/v1/friends/"+ben.ID, nil).Want(http.StatusNoContent)
	fake.waitFor("DeleteRoom dm:" + pair.ID)
	other := openDirect(t, ana, cai)
	fake.put("dm:"+other.ID, ana.ID, cai.ID)
	cai.Do(http.MethodPut, "/v1/blocks/"+ana.ID, nil).Want(http.StatusNoContent)
	fake.waitFor("DeleteRoom dm:" + other.ID)
	if fake.saw("DeleteRoom dm:only-ana") {
		t.Fatal("a call ana is in alone was ended")
	}
}

func TestLeavingAGroupDirectMessageDropsYouFromItsCall(t *testing.T) {
	s, fake := startWithLiveKit(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	befriend(t, ana, cai)
	group := openDirect(t, ana, ben, cai)
	fake.put("dm:"+group.ID, ana.ID, ben.ID, cai.ID)
	ben.Do(http.MethodDelete, "/v1/dms/"+group.ID+"/members/me", nil).Want(http.StatusNoContent)
	fake.waitFor("RemoveParticipant dm:" + group.ID + " " + ben.ID)
}

func TestLeavingOrLosingASpaceDropsYouFromItsVoiceCalls(t *testing.T) {
	s, fake := startWithLiveKit(t)
	owner, kept, removed, leaver := s.Person("owner"), s.Person("kept"), s.Person("removed"), s.Person("leaver")
	space := owner.Space("Harbor")
	owner.Invite(space, kept)
	owner.Invite(space, removed)
	owner.Invite(space, leaver)
	room := voiceChannel(t, owner, space)
	fake.put(room, owner.ID, kept.ID, removed.ID, leaver.ID)
	owner.Do(http.MethodDelete, "/v1/spaces/"+space+"/members/"+removed.ID, nil).Want(http.StatusNoContent)
	fake.waitFor("RemoveParticipant " + room + " " + removed.ID)
	leaver.Do(http.MethodPost, "/v1/spaces/"+space+"/leave", nil).Want(http.StatusNoContent)
	fake.waitFor("RemoveParticipant " + room + " " + leaver.ID)
	if fake.saw("RemoveParticipant " + room + " " + kept.ID) {
		t.Fatal("someone who stayed was dropped")
	}
}

func TestChangingRolesDropsWhoeverMayNoLongerBeInTheCall(t *testing.T) {
	s, fake := startWithLiveKit(t)
	owner, member, stranger := s.Person("owner"), s.Person("member"), s.Person("stranger")
	space := owner.Space("Harbor")
	owner.Invite(space, member)
	room := voiceChannel(t, owner, space)
	fake.put(room, owner.ID, member.ID, stranger.ID)
	var role struct {
		ID string `json:"id"`
	}
	owner.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]string{"name": "Crew"}).Want(http.StatusCreated).Decode(&role)
	owner.Do(http.MethodDelete, "/v1/spaces/"+space+"/roles/"+role.ID, nil).Want(http.StatusNoContent)
	fake.waitFor("RemoveParticipant " + room + " " + stranger.ID)
	if fake.saw("RemoveParticipant " + room + " " + member.ID) {
		t.Fatal("a member was dropped by a role change that did not touch them")
	}
}

func TestDeletingAVoiceChannelEndsItsCall(t *testing.T) {
	s, fake := startWithLiveKit(t)
	owner := s.Person("owner")
	space := owner.Space("Harbor")
	room := voiceChannel(t, owner, space)
	fake.put(room, owner.ID)
	channel := room[len("space:"+space+":voice:"):]
	owner.Do(http.MethodDelete, "/v1/spaces/"+space+"/conversations/"+channel, nil).Want(http.StatusNoContent)
	fake.waitFor("DeleteRoom " + room)
}
