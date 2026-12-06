package db

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/misty-org/misty-server/internal/devicetrust"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

func (f rolesFixture) recoveryKey(t *testing.T, user *User, device keyDevice, seed byte) ed25519.PrivateKey {
	t.Helper()
	recovery := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	signing := recovery.Public().(ed25519.PublicKey)
	sealing := bytes.Repeat([]byte{seed}, 32)
	if err := f.database.SetRecoveryKey(f.ctx, user.ID, device.id, signing, sealing,
		ed25519.Sign(device.key, RecoveryKeyRecord(user.ID, signing, sealing))); err != nil {
		t.Fatal(err)
	}
	return recovery
}

func (f rolesFixture) confirmByRecovery(t *testing.T, user *User, device keyDevice, recovery ed25519.PrivateKey) {
	t.Helper()
	f.hello(t, user, device)
	cert := certificateFor(user, device, devicetrust.SignerRecovery, "")
	if err := f.database.ConfirmAccountDevice(f.ctx, user.ID, cert, ed25519.Sign(recovery, cert)); err != nil {
		t.Fatalf("the recovery key couldn't confirm a new device: %v", err)
	}
}

func restartFor(user *User, projectID string, device keyDevice, signer ed25519.PrivateKey, generation, epoch, previous int64) KeyRestart {
	record := KeyRestartRecord(user.ID, projectID, device.id, device.public(), generation, epoch, previous)
	return KeyRestart{Generation: generation, Epoch: epoch, History: []byte("link"), Signature: ed25519.Sign(signer, record)}
}

func TestAProjectsKeysRestartOnlyWhenNoDeviceInItsGroupIsLeft(t *testing.T) {
	f := newRolesFixture(t, "key-restart")
	crewOld, restOld := newKeyDevice(11), newKeyDevice(12)
	f.confirmSelf(t, f.crew, crewOld)
	f.confirmSelf(t, f.rest, restOld)
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Restart")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	crewRecovery := f.recoveryKey(t, f.crew, crewOld, 21)
	restRecovery := f.recoveryKey(t, f.rest, restOld, 22)

	crewNew := newKeyDevice(13)
	f.confirmByRecovery(t, f.crew, crewNew, crewRecovery)
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID,
		restartFor(f.crew, project.ID, crewNew, crewRecovery, 1, 1, 0)); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a group that never started was restarted: %v", err)
	}

	if mine, err := f.database.ClaimProjectGenesis(f.ctx, f.crew.ID, crewOld.id, project.ID); err != nil || !mine {
		t.Fatalf("ClaimProjectGenesis() = %v, %v", mine, err)
	}
	if _, err := f.database.PostProjectCommit(f.ctx, f.crew.ID, crewOld.id, project.ID, MLSCommit{Epoch: 0, Commit: []byte("c1"), History: []byte("h1"),
		Welcomes: []MLSWelcome{{UserID: f.rest.ID, DeviceID: restOld.id, Payload: []byte("w1")}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID,
		restartFor(f.crew, project.ID, crewNew, crewRecovery, 1, 2, 1)); !errors.Is(err, ErrKeyGroupHeld) {
		t.Fatalf("the keys restarted while the person's old device still held them: %v", err)
	}
	if _, err := f.database.RemoveAccountDevice(f.ctx, f.crew.ID, crewOld.id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID,
		restartFor(f.crew, project.ID, crewNew, crewRecovery, 1, 2, 1)); !errors.Is(err, ErrKeyGroupHeld) {
		t.Fatalf("the keys restarted while another member's device could add this one: %v", err)
	}
	if _, err := f.database.RemoveAccountDevice(f.ctx, f.rest.ID, restOld.id); err != nil {
		t.Fatal(err)
	}

	restNew := newKeyDevice(14)
	f.confirmByRecovery(t, f.rest, restNew, restRecovery)
	if _, err := f.database.RestartProjectKeys(f.ctx, f.rest.ID, restNew.id, project.ID,
		restartFor(f.rest, project.ID, restNew, restRecovery, 1, 2, 1)); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who isn't an admin restarted keys other members' devices wait on: %v", err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID,
		restartFor(f.crew, project.ID, crewNew, crewNew.key, 1, 2, 1)); !errors.Is(err, ErrDeviceUntrusted) {
		t.Fatalf("a restart not signed by the recovery key was taken: %v", err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID,
		restartFor(f.crew, project.ID, crewNew, restRecovery, 1, 2, 1)); !errors.Is(err, ErrDeviceUntrusted) {
		t.Fatalf("a restart signed by someone else's recovery key was taken: %v", err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID,
		restartFor(f.crew, project.ID, crewNew, crewRecovery, 1, 1, 1)); !errors.Is(err, ErrEpochStale) {
		t.Fatalf("a restart below the minimum epoch was taken: %v", err)
	}
	restart := restartFor(f.crew, project.ID, crewNew, crewRecovery, 1, 2, 1)
	if epoch, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID, restart); err != nil || epoch != 2 {
		t.Fatalf("RestartProjectKeys() = %d, %v", epoch, err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.crew.ID, crewNew.id, project.ID, restart); !errors.Is(err, ErrEpochStale) {
		t.Fatalf("a restart was replayed: %v", err)
	}

	state, err := f.database.ProjectKeys(f.ctx, f.crew.ID, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Generation != 1 || state.GenerationEpoch != 2 || state.Epoch != 2 || state.MinEpoch != 2 || state.RotationPending ||
		state.Genesis != f.crew.ID+"/"+crewNew.id || state.RestartedFrom != 1 || !bytes.Equal(state.RestartSig, restart.Signature) {
		t.Fatalf("the restarted key state = %#v", state)
	}
	history, err := f.database.ProjectEpochHistory(f.ctx, f.crew.ID, crewNew.id, project.ID, 2)
	if err != nil || string(history[1]) != "h1" || string(history[2]) != "link" {
		t.Fatalf("the sealed history chain after the restart = %#v, %v", history, err)
	}
	if _, err := f.database.RegisterProjectPack(f.ctx, f.crew.ID, crewNew.id, project.ID, hex.EncodeToString(bytes.Repeat([]byte{9}, 32)), 10, 1); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a pack sealed under the old group's key was taken: %v", err)
	}
	if epoch, err := f.database.PostProjectCommit(f.ctx, f.crew.ID, crewNew.id, project.ID, MLSCommit{Epoch: 2, Commit: []byte("c3"), History: []byte("h3"),
		Welcomes: []MLSWelcome{{UserID: f.rest.ID, DeviceID: restNew.id, Payload: []byte("w3")}}}); err != nil || epoch != 3 {
		t.Fatalf("the restarted group couldn't add a member's device: %d, %v", epoch, err)
	}
	if _, err := f.database.RestartProjectKeys(f.ctx, f.rest.ID, restNew.id, project.ID,
		restartFor(f.rest, project.ID, restNew, restRecovery, 2, 4, 3)); !errors.Is(err, ErrKeyGroupHeld) {
		t.Fatalf("the keys restarted again while the new group was held: %v", err)
	}

	entries, err := f.database.SpaceAuditLog(f.ctx, f.owner.ID, f.space.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	restarted := false
	for _, entry := range entries {
		if entry.Action == "project.keys_restarted" && entry.SubjectID == project.ID && entry.ActorUserID == f.crew.ID {
			restarted = true
		}
	}
	if !restarted {
		t.Fatal("the restart is missing from the audit log")
	}
}
