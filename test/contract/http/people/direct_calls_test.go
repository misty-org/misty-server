package people

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestCallsAreOffWhenTheServerHasNoLiveKit(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	config := ana.Do(http.MethodGet, "/v1/calls/config", nil).Want(http.StatusOK).Map()
	if config["enabled"] != false || config["url"] != nil {
		t.Fatalf("call config without LiveKit %v", config)
	}
	ana.Do(http.MethodPost, "/v1/calls/dm:"+dm.ID+"/token", nil).Want(http.StatusServiceUnavailable)
	ana.Do(http.MethodPost, "/v1/calls/dm:"+dm.ID+"/moderate", map[string]string{"action": "mute", "person": ben.ID}).Want(http.StatusServiceUnavailable)
	ana.Do(http.MethodPost, "/v1/calls/livekit-events", map[string]string{"event": "room_started"}).Want(http.StatusNotFound)
	s.Anonymous().Do(http.MethodGet, "/v1/calls/config", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/calls/dm:"+dm.ID+"/token", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/calls/dm:"+dm.ID+"/moderate", map[string]string{"action": "mute", "person": ben.ID}).Want(http.StatusUnauthorized)
}

func TestOnlyAMemberCanRingADirectMessage(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	ana.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]any{"state": "ringing", "video": true,
		"sealed_keys": map[string]string{"key_one_ben": "c2VhbGVk"}, "sender_key_id": "key_one_ana"}).Want(http.StatusNoContent)
	ben.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]string{"state": "answered"}).Want(http.StatusNoContent)
	cai.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]string{"state": "ringing"}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]string{"state": "shouting"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]any{"state": "ringing", "sender_key_id": strings.Repeat("k", 65)}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]any{"state": "ringing",
		"sealed_keys": map[string]string{"key": strings.Repeat("s", 513)}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", "{").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/dms/"+dm.ID+"/call", map[string]string{"state": "ringing"}).Want(http.StatusUnauthorized)
}

func TestSomeoneWhoLeftAGroupCanNoLongerRingIt(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	befriend(t, ana, cai)
	group := openDirect(t, ana, ben, cai)
	ben.Do(http.MethodPost, "/v1/dms/"+group.ID+"/call", map[string]string{"state": "ringing"}).Want(http.StatusNoContent)
	ana.Do(http.MethodDelete, "/v1/dms/"+group.ID+"/members/me", nil).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, "/v1/dms/"+group.ID+"/call", map[string]string{"state": "ringing"}).Want(http.StatusForbidden)
}

func TestCallKeysAreSharedOnlyWithinTheDirectMessage(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, cai := s.Person("ana"), s.Person("ben"), s.Person("cai")
	befriend(t, ana, ben)
	dm := openDirect(t, ana, ben)
	publicKey := strings.Repeat("QUJD", 11)
	ana.Do(http.MethodPut, "/v1/me/call-keys/ana_key_1", map[string]string{"public_key": publicKey}).Want(http.StatusNoContent)
	cai.Do(http.MethodPut, "/v1/me/call-keys/cai_key_1", map[string]string{"public_key": publicKey}).Want(http.StatusNoContent)
	ana.Do(http.MethodPut, "/v1/me/call-keys/short", map[string]string{"public_key": publicKey}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/call-keys/ana_key_2", map[string]string{"public_key": "not a key!"}).Want(http.StatusBadRequest)
	var keys struct {
		Keys []struct {
			UserID    string `json:"user_id"`
			KeyID     string `json:"key_id"`
			PublicKey string `json:"public_key"`
		} `json:"keys"`
	}
	ben.Do(http.MethodGet, "/v1/dms/"+dm.ID+"/call-keys", nil).Want(http.StatusOK).Decode(&keys)
	if len(keys.Keys) != 1 || keys.Keys[0].UserID != ana.ID || keys.Keys[0].KeyID != "ana_key_1" || keys.Keys[0].PublicKey != publicKey {
		t.Fatalf("keys in the direct message %+v", keys.Keys)
	}
	cai.Do(http.MethodGet, "/v1/dms/"+dm.ID+"/call-keys", nil).Want(http.StatusNotFound)
	s.Anonymous().Do(http.MethodPut, "/v1/me/call-keys/ana_key_1", map[string]string{"public_key": publicKey}).Want(http.StatusUnauthorized)
}
