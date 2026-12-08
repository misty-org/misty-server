package people

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const (
	liveKitKey    = "journey-livekit-key"
	liveKitSecret = "journey-livekit-secret-that-is-long-enough"
)

type fakeLiveKit struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	rooms  map[string]map[string]bool
	calls  []string
}

func startWithLiveKit(t *testing.T) (*apitest.Server, *fakeLiveKit) {
	t.Helper()
	fake := &fakeLiveKit{t: t, rooms: map[string]map[string]bool{}}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.server.Close)
	t.Setenv("LIVEKIT_URL", "ws"+strings.TrimPrefix(fake.server.URL, "http"))
	t.Setenv("LIVEKIT_ADMIN_URL", fake.server.URL)
	t.Setenv("LIVEKIT_API_KEY", liveKitKey)
	t.Setenv("LIVEKIT_API_SECRET", liveKitSecret)
	return apitest.Start(t), fake
}

func (f *fakeLiveKit) put(room string, identities ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	people := map[string]bool{}
	for _, identity := range identities {
		people[identity] = true
	}
	f.rooms[room] = people
}

func (f *fakeLiveKit) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if _, err := jwt.Parse(token, func(*jwt.Token) (any, error) { return []byte(liveKitSecret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(liveKitKey)); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/twirp/livekit.RoomService/")
	var body struct {
		Room     string `json:"room"`
		Name     string `json:"name"`
		Identity string `json:"identity"`
		TrackSID string `json:"track_sid"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	room := body.Room + body.Name
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(method+" "+room+" "+body.Identity+" "+body.TrackSID))
	people, open := f.rooms[room]
	switch method {
	case "ListRooms":
		names := []string{}
		for name := range f.rooms {
			names = append(names, name)
		}
		sort.Strings(names)
		rooms := []map[string]any{}
		for _, name := range names {
			rooms = append(rooms, map[string]any{"sid": "RM_" + name, "name": name, "num_participants": len(f.rooms[name])})
		}
		writeFake(w, map[string]any{"rooms": rooms})
	case "CreateRoom":
		if !open {
			f.rooms[room] = map[string]bool{}
		}
		writeFake(w, map[string]any{"name": room})
	case "ListParticipants":
		if !open {
			http.Error(w, `{"code":"not_found"}`, http.StatusNotFound)
			return
		}
		list := []map[string]string{}
		for identity := range people {
			list = append(list, map[string]string{"sid": "PA_" + identity, "identity": identity})
		}
		writeFake(w, map[string]any{"participants": list})
	case "GetParticipant":
		if !people[body.Identity] {
			http.Error(w, `{"code":"not_found"}`, http.StatusNotFound)
			return
		}
		writeFake(w, map[string]any{"tracks": []map[string]any{
			{"sid": "TR_mic", "type": "AUDIO", "source": "MICROPHONE"},
			{"sid": "TR_cam", "type": "VIDEO", "source": "CAMERA"},
			{"sid": "TR_screen_audio", "type": 1, "source": 4},
			{"sid": "TR_quiet", "type": "AUDIO", "muted": true},
		}})
	case "RemoveParticipant":
		delete(people, body.Identity)
		writeFake(w, map[string]any{})
	case "DeleteRoom":
		delete(f.rooms, room)
		writeFake(w, map[string]any{})
	default:
		writeFake(w, map[string]any{})
	}
}

func writeFake(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeLiveKit) saw(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, made := range f.calls {
		if made == call {
			return true
		}
	}
	return false
}

func (f *fakeLiveKit) waitFor(call string) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f.saw(call) {
		if time.Now().After(deadline) {
			f.mu.Lock()
			made := append([]string(nil), f.calls...)
			f.mu.Unlock()
			f.t.Fatalf("LiveKit never got %q; it got %q", call, made)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func signedEvent(t *testing.T, body []byte, secret string) apitest.Header {
	t.Helper()
	sum := sha256.Sum256(body)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": liveKitKey, "sha256": base64.StdEncoding.EncodeToString(sum[:]),
		"exp": time.Now().Add(time.Minute).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return apitest.Header{"Authorization": "Bearer " + token}
}

func voiceChannel(t *testing.T, owner *apitest.Person, spaceID string) string {
	t.Helper()
	var channel struct {
		ID string `json:"id"`
	}
	owner.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/conversations", map[string]any{"title": "Lounge", "kind": "voice"}).
		Want(http.StatusCreated).Decode(&channel)
	if channel.ID == "" {
		t.Fatal("the voice channel has no id")
	}
	return "space:" + spaceID + ":voice:" + channel.ID
}
