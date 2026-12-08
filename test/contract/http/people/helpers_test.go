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

type listedPerson struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
}

func blockedBy(p *apitest.Person) []listedPerson {
	var list struct {
		Blocked []listedPerson `json:"blocked"`
	}
	p.Do(http.MethodGet, "/v1/blocks", nil).Want(http.StatusOK).Decode(&list)
	return list.Blocked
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
