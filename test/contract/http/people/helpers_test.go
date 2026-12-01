package people

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func befriend(t *testing.T, from, to *apitest.Person) {
	t.Helper()
	from.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": to.Username}).Want(http.StatusAccepted)
	to.Do(http.MethodPost, "/v1/friends/requests/"+from.ID+"/accept", nil).Want(http.StatusNoContent)
}

type friendsList struct {
	Friends  []listedPerson `json:"friends"`
	Incoming []listedPerson `json:"incoming"`
	Outgoing []listedPerson `json:"outgoing"`
	Blocked  []listedPerson `json:"blocked"`
}

type listedPerson struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

func friendsOf(p *apitest.Person) friendsList {
	var list friendsList
	p.Do(http.MethodGet, "/v1/friends", nil).Want(http.StatusOK).Decode(&list)
	return list
}

func listed(people []listedPerson, id string) bool {
	for _, person := range people {
		if person.UserID == id {
			return true
		}
	}
	return false
}

type direct struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	Members  []listedPerson `json:"members"`
	ReadOnly bool           `json:"read_only"`
}

func openDirect(t *testing.T, from *apitest.Person, others ...*apitest.Person) direct {
	t.Helper()
	ids := []string{}
	for _, other := range others {
		ids = append(ids, other.ID)
	}
	var dm direct
	from.Do(http.MethodPost, "/v1/dms", map[string]any{"user_ids": ids}).Want(http.StatusOK).Decode(&dm)
	if dm.ID == "" {
		t.Fatal("the direct message has no id")
	}
	return dm
}

func signInAgain(t *testing.T, p *apitest.Person, device string) *apitest.Person {
	t.Helper()
	again := *p
	again.Cookies = nil
	response := again.Do(http.MethodPost, "/v1/login", map[string]string{"email": p.Email, "password": apitest.Password},
		apitest.Header{"X-Misty-Device-Name": device})
	response.Want(http.StatusOK)
	again.Cookies = response.Result().Cookies()
	return &again
}

func pngOf(t *testing.T, width, height int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x += 7 {
		picture.Set(x, x%height, color.RGBA{R: 200, G: 80, B: 40, A: 255})
	}
	var out bytes.Buffer
	if err := png.Encode(&out, picture); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func refused(t *testing.T, response apitest.Response, what string) {
	t.Helper()
	if response.Code != http.StatusForbidden && response.Code != http.StatusNotFound {
		t.Fatalf("%s: status %d, want 403 or 404: %s", what, response.Code, response.Body.String())
	}
}
