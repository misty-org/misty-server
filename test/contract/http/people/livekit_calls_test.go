package people

import (
	"net/http"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestAMemberGetsACallTokenForTheirOwnRoomOnly(t *testing.T) {
	s, fake := startWithLiveKit(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	room := "dm:" + dm.ID
	config := ana.Do(http.MethodGet, "/v1/calls/config", nil).Want(http.StatusOK).Map()
	if config["enabled"] != true || config["url"] == nil {
		t.Fatalf("call config with LiveKit %v", config)
	}
	fake.put(room, ben.ID)
	var issued struct {
		Token  string   `json:"token"`
		Room   string   `json:"room"`
		People []string `json:"people"`
	}
	ana.Do(http.MethodPost, "/v1/calls/"+room+"/token", nil).Want(http.StatusOK).Decode(&issued)
	if issued.Room != room || len(issued.People) != 1 || issued.People[0] != ben.ID {
		t.Fatalf("token answer %+v", issued)
	}
	claims := jwt.MapClaims{}
	if _, err := jwt.ParseWithClaims(issued.Token, claims, func(*jwt.Token) (any, error) { return []byte(liveKitSecret), nil }); err != nil {
		t.Fatalf("the call token is not signed with the LiveKit secret: %v", err)
	}
	video, _ := claims["video"].(map[string]any)
	if claims["sub"] != ana.ID || video["room"] != room || video["roomJoin"] != true {
		t.Fatalf("token claims %v", claims)
	}
	if !fake.saw("CreateRoom " + room) {
		t.Fatal("the room was not prepared before the token")
	}
	cai.Do(http.MethodPost, "/v1/calls/"+room+"/token", nil).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/calls/lobby/token", nil).Want(http.StatusForbidden)
}

func TestACallTokenIsRefusedOnceTheRoomIsFull(t *testing.T) {
	s, fake := startWithLiveKit(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	room := "dm:" + dm.ID
	fake.put(room, "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8")
	ana.Do(http.MethodPost, "/v1/calls/"+room+"/token", nil).Want(http.StatusConflict)
}

func TestACallTokenStillComesWhenLiveKitCannotBeAsked(t *testing.T) {
	s, fake := startWithLiveKit(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	fake.server.Close()
	answer := ana.Do(http.MethodPost, "/v1/calls/dm:"+dm.ID+"/token", nil).Want(http.StatusOK).Map()
	if answer["token"] == "" || answer["people"] != nil {
		t.Fatalf("token without LiveKit's room list %v", answer)
	}
}

func TestOnlySomeoneAllowedToRemoveMembersCanModerateAVoiceCall(t *testing.T) {
	s, fake := startWithLiveKit(t)
	owner, member, other := s.Person("owner"), s.Person("member"), s.Person("other")
	space := owner.Space("Harbor")
	owner.Invite(space, member)
	owner.Invite(space, other)
	room := voiceChannel(t, owner, space)
	fake.put(room, owner.ID, member.ID, other.ID)
	member.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "mute", "person": other.ID}).Want(http.StatusForbidden)
	member.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "remove", "person": owner.ID}).Want(http.StatusForbidden)
	owner.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "mute", "person": member.ID}).Want(http.StatusNoContent)
	for _, track := range []string{"TR_mic", "TR_screen_audio"} {
		if !fake.saw("MutePublishedTrack " + room + " " + member.ID + " " + track) {
			t.Fatalf("the audio track %s was not muted", track)
		}
	}
	for _, track := range []string{"TR_cam", "TR_quiet"} {
		if fake.saw("MutePublishedTrack " + room + " " + member.ID + " " + track) {
			t.Fatalf("muting touched %s", track)
		}
	}
	owner.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "remove", "person": member.ID}).Want(http.StatusNoContent)
	if !fake.saw("RemoveParticipant " + room + " " + member.ID) {
		t.Fatal("the member was not removed from the call")
	}
	owner.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "mute", "person": member.ID}).Want(http.StatusBadGateway)
	owner.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "mute", "person": owner.ID}).Want(http.StatusBadRequest)
	owner.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "ban", "person": member.ID}).Want(http.StatusBadRequest)
	owner.Do(http.MethodPost, "/v1/calls/"+room+"/moderate", map[string]string{"action": "mute"}).Want(http.StatusBadRequest)
	owner.Do(http.MethodPost, "/v1/calls/dm:nothing/moderate", map[string]string{"action": "mute", "person": member.ID}).Want(http.StatusForbidden)
}
