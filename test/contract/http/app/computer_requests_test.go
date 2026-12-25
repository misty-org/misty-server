package app

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAskingAComputerOverHTTPAnswersInsideTheEnvelope(t *testing.T) {
	s := apitest.Start(t)
	laptop := s.Person("ana")
	phone := laptop.SignInAgain("dev_" + uuid.NewString())
	for _, device := range []*apitest.Person{laptop, phone} {
		if _, err := s.Database.HelloAccountDevice(t.Context(), laptop.ID, "", db.AccountDevice{ID: device.Device, Name: "Device", Platform: "macos"}); err != nil {
			t.Fatal(err)
		}
	}
	body := map[string]any{"request_id": "req_0123456789abcdef", "op": "workspaces.list", "args": map[string]any{}, "proof": "x"}
	var answer struct {
		OK    *bool
		Error map[string]any
	}
	response := phone.Do(http.MethodPost, "/v1/me/computers/"+laptop.Device+"/requests", body).Want(http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.OK == nil || *answer.OK || answer.Error["code"] != "invalid_proof" {
		t.Fatalf("answered %s", response.Body.String())
	}
	if _, ok := answer.Error["message"].(string); !ok {
		t.Fatalf("the error has no message: %s", response.Body.String())
	}
	phone.Do(http.MethodPost, "/v1/me/computers/"+laptop.Device+"/requests", "workspaces").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/me/computers/"+laptop.Device+"/requests", body).Want(http.StatusUnauthorized)
}
