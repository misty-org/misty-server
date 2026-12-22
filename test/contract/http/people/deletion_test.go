package people

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAccountDeletionNeedsConfirmationAndThePassword(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPost, "/v1/me/deletion", map[string]string{"password": apitest.Password, "confirmation": "delete"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/me/deletion", map[string]string{"password": "not it", "confirmation": "DELETE"}).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/me/deletion", "{").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/me/deletion", map[string]string{"password": apitest.Password, "confirmation": "DELETE"}).Want(http.StatusUnauthorized)
	ana.Do(http.MethodGet, "/v1/me/settings", nil).Want(http.StatusOK)
}

func TestAnOwnerOfASharedSpaceMustHandItOverBeforeDeletingTheirAccount(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	var blocked struct {
		Code   string `json:"code"`
		Spaces []struct {
			SpaceID string `json:"space_id"`
		} `json:"spaces"`
	}
	ana.Do(http.MethodPost, "/v1/me/deletion", map[string]string{"password": apitest.Password, "confirmation": "DELETE"}).
		Want(http.StatusConflict).Decode(&blocked)
	if blocked.Code != "account_deletion_space_ownership" || len(blocked.Spaces) != 1 {
		t.Fatalf("deletion blocked with %+v", blocked)
	}
}

func TestADeletedAccountLosesItsPicturesAndCalls(t *testing.T) {
	s, fake := startWithLiveKit(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	club := ben.Space("Club")
	ben.Invite(club, ana)
	room := voiceChannel(t, ben, club)
	ana.Do(http.MethodPut, "/v1/me/avatar", pngOf(t, 32, 32), pngType).Want(http.StatusOK)
	avatar, err := s.Database.GetUserAvatarReference(ana.ID)
	if err != nil {
		t.Fatal(err)
	}
	fake.put(room, ana.ID, ben.ID)
	var started struct {
		Request struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"request"`
		StatusToken string `json:"status_token"`
	}
	ana.Do(http.MethodPost, "/v1/me/deletion", map[string]string{"password": apitest.Password, "confirmation": "DELETE"}).
		Want(http.StatusAccepted).Decode(&started)
	if started.Request.ID == "" || started.StatusToken == "" {
		t.Fatalf("deletion answer %+v", started)
	}
	again := ana.Do(http.MethodPost, "/v1/me/deletion", map[string]string{"password": apitest.Password, "confirmation": "DELETE"})
	if again.Code == http.StatusAccepted {
		t.Fatal("a second deletion request was accepted")
	}
	done, err := s.Spaces.ProcessAccountDeletions(context.Background(), 10)
	if err != nil || done < 1 {
		t.Fatalf("processing deletions: %d %v", done, err)
	}
	reader, _, err := s.LibraryStore.Open(context.Background(), avatar.ObjectKey)
	if err == nil {
		reader.Close()
		t.Fatal("the deleted account's avatar is still stored")
	}
	if !errors.Is(err, api.ErrLibraryObjectNotFound) {
		t.Fatal(err)
	}
	fake.waitFor("RemoveParticipant " + room + " " + ana.ID)
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/avatar", nil).Want(http.StatusNotFound)
	err = s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE account_deletion_requests SET purge_after=now()-interval '1 minute' WHERE id=$1`, started.Request.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if purged, err := s.Spaces.PurgeDueAccountDeletions(context.Background(), 10); err != nil || purged < 1 {
		t.Fatalf("purging due deletions: %d %v", purged, err)
	}
	if user, _ := s.Database.GetUserByID(ana.ID); user != nil {
		t.Fatal("the purged account still exists")
	}
	s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}).Want(http.StatusUnauthorized)
}
