package people

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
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

func TestADeletedAccountLosesItsPicturesCallsAndConnections(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	t.Setenv("SPACE_LINK_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(key))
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
	connect(t, s, key, ana.ID, "conn_onedrive_"+ana.ID, "onedrive", `{"Token":{"access_token":"local-only"}}`)
	connect(t, s, key, ana.ID, "conn_dropbox_"+ana.ID, "dropbox", `{"Token":{}}`)
	connect(t, s, nil, ana.ID, "conn_drive_"+ana.ID, "drive", "")
	workshop := ana.Space("Workshop")
	credential(t, s, key, ana.ID, workshop, "cred_github_"+ana.ID, "github", "github", `{"Token":{"access_token":"x"}}`)
	credential(t, s, key, ana.ID, workshop, "cred_google_"+ana.ID, "google", "google_calendar", `{"Token":{}}`)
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
	status := revocationStatus(t, s, ana.ID)
	want := map[string]string{
		"onedrive:conn_onedrive_" + ana.ID:         "local_revocation",
		"dropbox:conn_dropbox_" + ana.ID:           "no_token_local_revocation",
		"drive:conn_drive_" + ana.ID:               "credential_unreadable_local_revocation",
		"integration:github:cred_github_" + ana.ID: "local_revocation",
		"integration:google:cred_google_" + ana.ID: "no_token_local_revocation",
	}
	for name, value := range want {
		if status[name] != value {
			t.Fatalf("revocation of %s = %q, want %q (all: %v)", name, status[name], value, status)
		}
	}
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

func seal(t *testing.T, key []byte, purpose, secret string) ([]byte, []byte) {
	t.Helper()
	ciphertext, nonce := []byte("unreadable"), make([]byte, 12)
	if key == nil {
		return ciphertext, nonce
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rand.Read(nonce)
	return aead.Seal(nil, nonce, []byte(secret), []byte("misty-provider-v2:"+purpose)), nonce
}

func credential(t *testing.T, s *apitest.Server, key []byte, userID, spaceID, id, provider, purpose, secret string) {
	t.Helper()
	ciphertext, nonce := seal(t, key, purpose, secret)
	err := s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO space_provider_credentials(id,integration_id,space_id,user_id,provider,ciphertext,nonce)
			VALUES($1,$1,$2,$3,$4,$5,$6)`, id, spaceID, userID, provider, ciphertext, nonce)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func connect(t *testing.T, s *apitest.Server, key []byte, userID, id, provider, secret string) {
	t.Helper()
	ciphertext, nonce := seal(t, key, provider, secret)
	err := s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO cloud_connections(id,user_id,provider,name,account_id,credential_ciphertext,credential_nonce)
			VALUES($1,$2,$3,$3,'account',$4,$5)`, id, userID, provider, ciphertext, nonce)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func revocationStatus(t *testing.T, s *apitest.Server, userID string) map[string]string {
	t.Helper()
	var raw []byte
	err := s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT provider_revocation_status FROM account_deletion_requests WHERE user_id=$1`, userID).Scan(&raw)
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("revocation status %s: %v", raw, err)
	}
	return out
}
