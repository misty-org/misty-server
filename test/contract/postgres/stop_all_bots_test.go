package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func TestAStoppedBotWorksAgainOnceItsOwnerSignsForIt(t *testing.T) {
	f := newRolesFixture(t, "stop-all")
	mac := f.signingDevice(t, f.crew, memoryDevice)
	f.bot(t, f.rest, "bot_theirs")
	no := false
	sign := func(id string, version, revision int64) error {
		t.Helper()
		card := json.RawMessage(`{"name":"Harbor","provider":"claude"}`)
		payload, err := CanonicalBotCardPayload(id, card, version)
		if err != nil {
			t.Fatal(err)
		}
		signature, err := security.SignRecord(mac.present, security.DomainBotCard, payload, version, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.database.UpsertOwnerBot(f.ctx, f.crew.ID, PutOwnerBotInput{ID: id, Name: "Harbor", Provider: "claude", ThreadID: id + "_first",
			DefaultDeviceID: memoryDevice, CallerDeviceID: memoryDevice, CardJSON: card, CardVersion: version, CardSignature: signature,
			SignedByDeviceID: memoryDevice, ExpectedRevision: revision, RequiresReconfirm: &no})
		return err
	}
	for _, id := range []string{"bot_one", "bot_two"} {
		if err := sign(id, 1, 0); err != nil {
			t.Fatal(err)
		}
	}
	job := func(id string) error {
		_, err := f.database.CreateBotJob(f.ctx, f.crew.ID, CreateBotJobInput{ID: "job_" + id, BotID: id, SessionID: id + "_first",
			DeviceID: memoryDevice, OriginKind: "user"})
		return err
	}
	if _, err := f.database.StopAllBots(f.ctx, f.crew.ID); err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	rows, err := f.database.Conn.Query(`SELECT id,requires_reconfirm FROM owner_bots`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var waits bool
		if err := rows.Scan(&id, &waits); err != nil {
			t.Fatal(err)
		}
		held[id] = waits
	}
	if err := rows.Err(); err != nil || !held["bot_one"] || !held["bot_two"] || held["bot_theirs"] {
		t.Fatalf("Bots that wait for their owner = %v, %v", held, err)
	}
	if err := job("bot_one"); !errors.Is(err, ErrBotRequiresReconfirm) {
		t.Fatalf("a job of a stopped Bot = %v", err)
	}

	// Signing for one Bot is for that one alone.
	var revision int64
	if err := f.database.Conn.QueryRow(`SELECT revision FROM owner_bots WHERE id='bot_one'`).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err := sign("bot_one", 2, revision); err != nil {
		t.Fatal(err)
	}
	if err := job("bot_one"); err != nil {
		t.Fatalf("a job after signing = %v", err)
	}
	if err := job("bot_two"); !errors.Is(err, ErrBotRequiresReconfirm) {
		t.Fatalf("a job of the other Bot = %v", err)
	}
}
