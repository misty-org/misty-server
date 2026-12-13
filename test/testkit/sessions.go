package testkit

import (
	"context"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

type BoundSession struct {
	UserID  string
	SID     string
	Access  string
	Refresh string
	Key     *ProofKey
}

func (s BoundSession) PublicID() string { return security.SessionPublicID(s.SID) }

func NewBoundSession(t testing.TB, database *db.Database, userID, name string) BoundSession {
	t.Helper()
	return NewDeviceSession(t, database, userID, name, "")
}

func NewDeviceSession(t testing.TB, database *db.Database, userID, name, deviceID string) BoundSession {
	t.Helper()
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	key := NewProofKey()
	expires := time.Now().Add(time.Hour)
	access, err := signer.Mint(userID, sid, "access", key.Thumbprint(), time.Now().Add(security.AccessTokenTTL))
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := signer.Mint(userID, sid, "refresh", key.Thumbprint(), expires)
	if err != nil {
		t.Fatal(err)
	}
	session := db.NewSession{SessionHash: security.HashToken(sid), RefreshHash: security.HashToken(refresh), UserID: userID,
		JKT: key.Thumbprint(), Name: name, Client: db.SessionClientDesktop, DeviceID: deviceID, Expires: expires}
	if err := database.CreateBoundSession(context.Background(), session, db.SignInAlerts{}); err != nil {
		t.Fatal(err)
	}
	return BoundSession{UserID: userID, SID: sid, Access: access, Refresh: refresh, Key: key}
}
