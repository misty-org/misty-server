package apitest

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/app"
	envconfig "github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/test/testkit"
)

const Password = "correct horse battery staple"

type Server struct {
	*app.Server
	Blobs *BlobStore
	T     *testing.T
	run   string
}

var addresses atomic.Int64

func Start(t *testing.T) *Server {
	t.Helper()
	if envconfig.Getenv("TEST_DB_HOST") == "" {
		t.Skip("requires the disposable PostgreSQL from misty dev server test --isolated")
	}
	testkit.ApplyDatabaseEnvironment(t)
	blobs := NewBlobStore(envconfig.Getenv("MISTY_PUBLIC_API_URL"))
	server, err := app.CreateServerWithStore(blobs)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	blobs.Mount(server.Router)
	if err := server.Database.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Database.Conn.Close() })
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	return &Server{Server: server, Blobs: blobs, T: t, run: hex.EncodeToString(suffix)}
}

func nextAddress() string {
	n := addresses.Add(1)
	return "198.18." + strconv.FormatInt((n/250)%250, 10) + "." + strconv.FormatInt(n%250+1, 10) + ":4000"
}

type Person struct {
	ID       string
	Username string
	Email    string
	Address  string
	Cookies  []*http.Cookie
	Bearer   string
	Token    string
	Device   string
	Key      *testkit.ProofKey
	s        *Server
}

func (s *Server) Anonymous() *Person {
	return &Person{s: s, Address: nextAddress(), Key: testkit.NewProofKey()}
}

func (s *Server) Person(name string) *Person {
	s.T.Helper()
	p := &Person{s: s, Address: nextAddress(), Username: name + "_" + s.run, Email: name + "_" + s.run + "@journey.test",
		Device: "dev_" + uuid.NewString(), Key: testkit.NewProofKey()}
	user, err := s.Database.CreateUserWithUsername(p.Username, p.Email, Password)
	if err != nil {
		s.T.Fatalf("create %s: %v", name, err)
	}
	p.ID = user.ID
	response := p.Do(http.MethodPost, "/v1/login", map[string]string{"email": p.Email, "password": Password},
		Header{"X-Misty-Device": p.Device})
	if response.Code != http.StatusOK {
		s.T.Fatalf("sign in %s = %d %s", name, response.Code, response.Body.String())
	}
	p.Cookies = response.Result().Cookies()
	return p
}

func (p *Person) SignInAgain(device string) *Person {
	p.s.T.Helper()
	again := *p
	again.Cookies, again.Device = nil, device
	response := again.Do(http.MethodPost, "/v1/login", map[string]string{"email": p.Email, "password": Password},
		Header{"X-Misty-Device": device})
	if response.Code != http.StatusOK {
		p.s.T.Fatalf("sign %s in again = %d %s", p.Username, response.Code, response.Body.String())
	}
	again.Cookies = response.Result().Cookies()
	return &again
}

type Response struct {
	*httptest.ResponseRecorder
	t *testing.T
}

func (r Response) Decode(into any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body.Bytes(), into); err != nil {
		r.t.Fatalf("decode %d %s: %v", r.Code, r.Body.String(), err)
	}
}

func (r Response) Map() map[string]any {
	r.t.Helper()
	out := map[string]any{}
	r.Decode(&out)
	return out
}

func (r Response) Want(code int) Response {
	r.t.Helper()
	if r.Code != code {
		r.t.Fatalf("status %d, want %d: %s", r.Code, code, r.Body.String())
	}
	return r
}

type Header map[string]string

func (p *Person) Do(method, path string, body any, headers ...Header) Response {
	p.s.T.Helper()
	var reader io.Reader = http.NoBody
	switch value := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(value)
	case string:
		reader = bytes.NewReader([]byte(value))
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			p.s.T.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request := httptest.NewRequest(method, path, reader)
	request.RemoteAddr = p.Address
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "tauri://localhost")
	request.Header.Set("X-Misty-CSRF", "1")
	if p.Bearer != "" {
		request.Header.Set("Authorization", "Bearer "+p.Bearer)
	}
	if p.Token != "" {
		request.Header.Set("Authorization", "DPoP "+p.Token)
	}
	if p.Key != nil {
		request.Header.Set("DPoP", p.Key.Proof(method, path, p.Token))
	}
	for _, set := range headers {
		for name, value := range set {
			if value == "" {
				request.Header.Del(name)
			} else {
				request.Header.Set(name, value)
			}
		}
	}
	for _, cookie := range p.Cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	p.s.Router.ServeHTTP(recorder, request)
	return Response{ResponseRecorder: recorder, t: p.s.T}
}

var keys atomic.Int64

func Key() Header {
	return Header{"Idempotency-Key": "journey-" + strconv.FormatInt(keys.Add(1), 10)}
}

func (p *Person) Space(name string) string {
	p.s.T.Helper()
	var created struct {
		Space struct {
			ID string `json:"id"`
		} `json:"space"`
	}
	p.Do(http.MethodPost, "/v1/spaces", map[string]string{"name": name}, Key()).Want(http.StatusCreated).Decode(&created)
	if created.Space.ID == "" {
		p.s.T.Fatal("the new Space has no id")
	}
	return created.Space.ID
}

func (p *Person) Invite(spaceID string, other *Person) {
	p.s.T.Helper()
	var invite struct {
		ID string `json:"id"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/invitations", map[string]string{"email": other.Email}, Key()).
		Want(http.StatusCreated).Decode(&invite)
	other.Do(http.MethodPost, "/v1/spaces/invitations/"+invite.ID+"/accept", nil, Key()).Want(http.StatusOK)
}
