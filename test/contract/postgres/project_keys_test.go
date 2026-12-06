package db

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/devicetrust"
	. "github.com/misty-org/misty-server/internal/platform/db"
)

type keyDevice struct {
	id  string
	key ed25519.PrivateKey
}

func newKeyDevice(seed byte) keyDevice {
	return keyDevice{id: "dev_" + uuid.NewString(), key: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))}
}

func (d keyDevice) public() []byte { return d.key.Public().(ed25519.PublicKey) }

func (f rolesFixture) hello(t *testing.T, user *User, device keyDevice) {
	t.Helper()
	if _, err := f.database.HelloAccountDevice(f.ctx, user.ID, "", AccountDevice{ID: device.id, Name: "Mac", Platform: "macos",
		EndpointID: hex.EncodeToString(device.public())}); err != nil {
		t.Fatal(err)
	}
}

func certificateFor(user *User, device keyDevice, kind, signerID string) []byte {
	return devicetrust.Certificate{UserID: user.ID, DeviceID: device.id, PublicKey: device.public(), SignerKind: kind, SignerID: signerID, CreatedMS: 1}.Bytes()
}

func (f rolesFixture) confirmSelf(t *testing.T, user *User, device keyDevice) {
	t.Helper()
	f.hello(t, user, device)
	cert := certificateFor(user, device, devicetrust.SignerSelf, "")
	if err := f.database.ConfirmAccountDevice(f.ctx, user.ID, cert, ed25519.Sign(device.key, cert)); err != nil {
		t.Fatalf("first device of %s couldn't confirm itself: %v", user.Email, err)
	}
}

func TestDevicesAreConfirmedOnlyByTheAccountsOwnDevices(t *testing.T) {
	f := newRolesFixture(t, "device-trust")
	first, second, third := newKeyDevice(1), newKeyDevice(2), newKeyDevice(3)
	f.confirmSelf(t, f.crew, first)

	f.hello(t, f.crew, second)
	selfCert := certificateFor(f.crew, second, devicetrust.SignerSelf, "")
	if err := f.database.ConfirmAccountDevice(f.ctx, f.crew.ID, selfCert, ed25519.Sign(second.key, selfCert)); !errors.Is(err, ErrDeviceUntrusted) {
		t.Fatalf("a second device confirmed itself: %v", err)
	}
	byFirst := certificateFor(f.crew, second, devicetrust.SignerDevice, first.id)
	if err := f.database.ConfirmAccountDevice(f.ctx, f.crew.ID, byFirst, ed25519.Sign(second.key, byFirst)); !errors.Is(err, ErrDeviceUntrusted) {
		t.Fatalf("a certificate not signed by the named device was accepted: %v", err)
	}
	if err := f.database.ConfirmAccountDevice(f.ctx, f.rest.ID, byFirst, ed25519.Sign(first.key, byFirst)); !errors.Is(err, ErrDeviceUntrusted) {
		t.Fatalf("another account confirmed this account's device: %v", err)
	}
	if err := f.database.ConfirmAccountDevice(f.ctx, f.crew.ID, byFirst, ed25519.Sign(first.key, byFirst)); err != nil {
		t.Fatalf("a confirmed device couldn't confirm a new one: %v", err)
	}

	f.hello(t, f.crew, keyDevice{id: second.id, key: third.key})
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Keys")})
	if err != nil {
		t.Fatal(err)
	}
	state, err := f.database.ProjectKeys(f.ctx, f.crew.ID, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, device := range state.Roster {
		if device.DeviceID == second.id {
			t.Fatal("a device whose key was swapped kept its confirmation")
		}
	}
}

func TestARemovalRotatesTheProjectKeyBeforeAnythingNewIsWritten(t *testing.T) {
	f := newRolesFixture(t, "key-rotation")
	crewDevice, restDevice := newKeyDevice(4), newKeyDevice(5)
	f.confirmSelf(t, f.crew, crewDevice)
	f.confirmSelf(t, f.rest, restDevice)
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Rotation")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	if mine, err := f.database.ClaimProjectGenesis(f.ctx, f.crew.ID, crewDevice.id, project.ID); err != nil || !mine {
		t.Fatalf("ClaimProjectGenesis() = %v, %v", mine, err)
	}
	if mine, err := f.database.ClaimProjectGenesis(f.ctx, f.rest.ID, restDevice.id, project.ID); err != nil || mine {
		t.Fatalf("a second device became the group's genesis: %v, %v", mine, err)
	}
	if err := f.database.PublishKeyPackages(f.ctx, f.rest.ID, restDevice.id, [][]byte{[]byte("kp")}); err != nil {
		t.Fatal(err)
	}
	if pkg, err := f.database.ClaimKeyPackage(f.ctx, f.crew.ID, crewDevice.id, project.ID, f.rest.ID, restDevice.id); err != nil || string(pkg) != "kp" {
		t.Fatalf("ClaimKeyPackage() = %q, %v", pkg, err)
	}
	if _, err := f.database.ClaimKeyPackage(f.ctx, f.crew.ID, crewDevice.id, project.ID, f.rest.ID, restDevice.id); !errors.Is(err, ErrNoKeyPackage) {
		t.Fatalf("a key package was handed out twice: %v", err)
	}
	commit := MLSCommit{Epoch: 0, Commit: []byte("c1"), History: []byte("h1"),
		Welcomes: []MLSWelcome{{UserID: f.rest.ID, DeviceID: restDevice.id, Payload: []byte("w1")}}}
	if epoch, err := f.database.PostProjectCommit(f.ctx, f.crew.ID, crewDevice.id, project.ID, commit); err != nil || epoch != 1 {
		t.Fatalf("PostProjectCommit() = %d, %v", epoch, err)
	}
	if _, err := f.database.PostProjectCommit(f.ctx, f.rest.ID, restDevice.id, project.ID, commit); !errors.Is(err, ErrEpochStale) {
		t.Fatalf("a commit for an old epoch was accepted: %v", err)
	}
	messages, err := f.database.ProjectMLSMessages(f.ctx, f.rest.ID, restDevice.id, project.ID, 0)
	if err != nil || len(messages) != 2 {
		t.Fatalf("the added device's messages = %#v, %v", messages, err)
	}

	pack := func(epoch uint64) error {
		_, err := f.database.RegisterProjectPack(f.ctx, f.crew.ID, crewDevice.id, project.ID, hex.EncodeToString(bytes.Repeat([]byte{byte(epoch) + 1}, 32)), 10, epoch)
		return err
	}
	if err := pack(1); err != nil {
		t.Fatalf("a pack at the current epoch was refused: %v", err)
	}
	if err := pack(2); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a pack from a future epoch was accepted: %v", err)
	}
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if err := pack(1); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a pack sealed under the removed member's key was accepted: %v", err)
	}
	if _, err := f.database.ProjectMLSMessages(f.ctx, f.rest.ID, restDevice.id, project.ID, 0); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a removed member still reads the key group: %v", err)
	}
	if _, err := f.database.PostProjectCommit(f.ctx, f.crew.ID, crewDevice.id, project.ID,
		MLSCommit{Epoch: 1, Commit: []byte("c2"), History: []byte("h2")}); err != nil {
		t.Fatal(err)
	}
	if err := pack(2); err != nil {
		t.Fatalf("a pack under the rotated key was refused: %v", err)
	}
	state, err := f.database.ProjectKeys(f.ctx, f.crew.ID, project.ID)
	if err != nil || state.RotationPending || state.Epoch != 2 || len(state.Roster) != 1 {
		t.Fatalf("after rotation = %#v, %v", state, err)
	}
}

func TestALeakedInviteIsUselessToAnotherAccount(t *testing.T) {
	f := newRolesFixture(t, "invite-binding")
	stranger, err := f.database.CreateUser("invite-binding-stranger@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	invitee, err := f.database.CreateUser("invite-binding-invitee@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := f.database.TestingInviteToSpace(f.ctx, f.owner.ID, f.space.ID, invitee.Email)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, stranger.ID, invite.ID, true); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("another account used the invite: %v", err)
	}
	if _, err := f.database.SetSpaceSecurity(f.ctx, f.owner.ID, f.space.ID, SpaceSecurity{ApproveJoins: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, invitee.ID, invite.ID, true); !errors.Is(err, ErrSpaceJoinPending) {
		t.Fatalf("a join skipped approval: %v", err)
	}
	if _, err := f.database.SpaceProjects(f.ctx, invitee.ID, f.space.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("someone waiting for approval reached the Space: %v", err)
	}
	if _, err := f.database.RespondToSpaceInvite(f.ctx, invitee.ID, invite.ID, true); !errors.Is(err, ErrSpaceInviteNotFound) {
		t.Fatalf("an invite was used twice: %v", err)
	}
	if err := f.database.DecideSpaceJoin(f.ctx, f.rest.ID, f.space.ID, invitee.ID, true); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member without moderation approved a join: %v", err)
	}
	if err := f.database.DecideSpaceJoin(f.ctx, f.owner.ID, f.space.ID, invitee.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpaceProjects(f.ctx, invitee.ID, f.space.ID); err != nil {
		t.Fatalf("an approved member couldn't reach the Space: %v", err)
	}
	entries, err := f.database.SpaceAuditLog(f.ctx, f.owner.ID, f.space.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		seen[entry.Action] = true
	}
	for _, action := range []string{"member.invited", "join.requested", "join.approved", "member.joined", "space.security"} {
		if !seen[action] {
			t.Fatalf("the audit log is missing %s: %v", action, seen)
		}
	}
	if _, err := f.database.SpaceAuditLog(f.ctx, f.rest.ID, f.space.ID, 0); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member read the audit log: %v", err)
	}
}

func TestASpaceCanRequireASecondFactor(t *testing.T) {
	f := newRolesFixture(t, "second-factor")
	if _, err := f.database.SetSpaceSecurity(f.ctx, f.owner.ID, f.space.ID, SpaceSecurity{RequireSecondFactor: true}); !errors.Is(err, ErrSecondFactorNeeded) {
		t.Fatalf("an owner without a second factor required one: %v", err)
	}
	if err := f.database.StartSecondFactor(f.ctx, f.owner.ID, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UseSecondFactorStep(f.ctx, f.owner.ID, 10, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UseSecondFactorStep(f.ctx, f.owner.ID, 10, false, nil); !errors.Is(err, ErrSecondFactorChallenge) {
		t.Fatalf("a code's time step was used twice: %v", err)
	}
	if _, err := f.database.SetSpaceSecurity(f.ctx, f.owner.ID, f.space.ID, SpaceSecurity{RequireSecondFactor: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SpaceProjects(f.ctx, f.rest.ID, f.space.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member without a second factor reached a Space that requires one: %v", err)
	}
	if _, err := f.database.SpaceProjects(f.ctx, f.owner.ID, f.space.ID); err != nil {
		t.Fatalf("the owner with a second factor couldn't reach the Space: %v", err)
	}
}

func sealedLive(epoch byte, body string) []byte {
	return append(append([]byte("MSL1"), 0, 0, 0, 0, 0, 0, 0, epoch), body...)
}

func TestOnlyABranchsOwnerWritesItsLiveState(t *testing.T) {
	f := newRolesFixture(t, "live-branches")
	crewDevice, restDevice := newKeyDevice(6), newKeyDevice(7)
	f.confirmSelf(t, f.crew, crewDevice)
	f.confirmSelf(t, f.rest, restDevice)
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Live")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	branch := f.crew.Username + "/login"
	first, err := f.database.AppendLiveUpdates(f.ctx, f.crew.ID, crewDevice.id, project.ID, branch, [][]byte{sealedLive(0, "a"), sealedLive(0, "b")})
	if err != nil {
		t.Fatalf("the owner couldn't write their branch: %v", err)
	}
	if _, err := f.database.AppendLiveUpdates(f.ctx, f.rest.ID, restDevice.id, project.ID, branch, [][]byte{sealedLive(0, "x")}); !errors.Is(err, ErrLiveNotYours) {
		t.Fatalf("someone else wrote the branch: %v", err)
	}
	if _, err := f.database.AppendLiveUpdates(f.ctx, f.crew.ID, crewDevice.id, project.ID, "main", [][]byte{sealedLive(0, "x")}); !errors.Is(err, ErrLiveNotYours) {
		t.Fatalf("main took live edits: %v", err)
	}
	if _, err := f.database.AppendLiveUpdates(f.ctx, f.crew.ID, crewDevice.id, project.ID, branch, [][]byte{[]byte("plain text")}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unsealed update was taken: %v", err)
	}
	state, err := f.database.LiveBranch(f.ctx, f.rest.ID, project.ID, branch, 0)
	if err != nil || len(state.Updates) != 2 || string(state.Updates[1].Sealed) != string(sealedLive(0, "b")) {
		t.Fatalf("a member's view of the branch = %#v, %v", state, err)
	}
	if err := f.database.PutLiveSnapshot(f.ctx, f.crew.ID, crewDevice.id, project.ID, branch, first, sealedLive(0, "ab")); err != nil {
		t.Fatal(err)
	}
	state, err = f.database.LiveBranch(f.ctx, f.rest.ID, project.ID, branch, 0)
	if err != nil || state.Snapshot == nil || state.Snapshot.CoversID != first || len(state.Updates) != 0 {
		t.Fatalf("after the snapshot = %#v, %v", state, err)
	}
	if err := f.database.RemoveProjectMember(f.ctx, f.crew.ID, f.space.ID, project.ID, f.rest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.AppendLiveUpdates(f.ctx, f.crew.ID, crewDevice.id, project.ID, branch, [][]byte{sealedLive(0, "c")}); !errors.Is(err, ErrEpochRefused) {
		t.Fatalf("a live edit under the removed member's key was taken: %v", err)
	}
	if _, err := f.database.LiveBranch(f.ctx, f.rest.ID, project.ID, branch, 0); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a removed member still reads the branch: %v", err)
	}
}

func sealedMail(body string) []byte {
	return append(append([]byte("MSM1"), 0, 0, 0, 0, 0, 0, 0, 0), body...)
}

func TestAgentsMessageAgentsOnlyWithinTheirProjectAndWithinLimits(t *testing.T) {
	f := newRolesFixture(t, "agent-mail")
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Mail")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	other, err := f.database.CreateSpaceProject(f.ctx, f.owner.ID, f.space.ID, SpaceProjectInput{Name: words("Other")})
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []struct {
		user    *User
		id      string
		project string
	}{{f.crew, "juno", project.ID}, {f.rest, "milo", project.ID}, {f.owner, "outside", other.ID}} {
		if _, err := f.database.PutSpaceAgent(f.ctx, agent.user.ID, f.space.ID, agent.id,
			SpaceAgentDefinition{ProjectID: agent.project, Name: agent.id, EngineID: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := f.database.SendAgentMessage(f.ctx, f.crew.ID, project.ID, "juno", "milo", sealedMail("login.go:42 collides"), nil)
	if err != nil || first.Hop != 0 || first.WakesAgent || first.FromUserID != f.crew.ID {
		t.Fatalf("SendAgentMessage() = %#v, %v", first, err)
	}
	if _, err := f.database.SendAgentMessage(f.ctx, f.crew.ID, project.ID, "juno", "outside", sealedMail("hi"), nil); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("a message reached an agent of another project: %v", err)
	}
	if _, err := f.database.SendAgentMessage(f.ctx, f.crew.ID, project.ID, "juno", "milo", []byte("plain"), nil); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("an unsealed message was taken: %v", err)
	}
	if _, err := f.database.SendAgentMessage(f.ctx, f.crew.ID, project.ID, "juno", "milo", sealedMail("x"), &first.ID); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a reply claimed a message sent to someone else: %v", err)
	}
	reply, err := f.database.SendAgentMessage(f.ctx, f.rest.ID, project.ID, "milo", "juno", sealedMail("ok"), &first.ID)
	if err != nil || reply.Hop != 1 {
		t.Fatalf("a reply = %#v, %v", reply, err)
	}
	second, err := f.database.SendAgentMessage(f.ctx, f.crew.ID, project.ID, "juno", "milo", sealedMail("thanks"), &reply.ID)
	if err != nil || second.Hop != 2 {
		t.Fatalf("a second hop = %#v, %v", second, err)
	}
	if _, err := f.database.SendAgentMessage(f.ctx, f.rest.ID, project.ID, "milo", "juno", sealedMail("again"), &second.ID); !errors.Is(err, ErrMailHops) {
		t.Fatalf("a third hop went through: %v", err)
	}
	if err := f.database.SetAgentWake(f.ctx, f.rest.ID, f.space.ID, "milo", true); err != nil {
		t.Fatal(err)
	}
	inbox, err := f.database.AgentMailbox(f.ctx, f.rest.ID, project.ID, "milo", 0)
	if err != nil || len(inbox) != 3 || !inbox[0].WakesAgent || inbox[1].WakesAgent {
		t.Fatalf("Milo's mailbox = %#v, %v", inbox, err)
	}
	if err := f.database.MarkAgentMessageRead(f.ctx, f.crew.ID, project.ID, first.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone other than Milo's person read his mail for him: %v", err)
	}
	for range MaxMailPerPairHour {
		if _, err := f.database.SendAgentMessage(f.ctx, f.crew.ID, project.ID, "juno", "milo", sealedMail("spam"), nil); err != nil {
			if errors.Is(err, ErrMailRateLimited) {
				return
			}
			t.Fatal(err)
		}
	}
	t.Fatal("the pair's rate cap never stopped the messages")
}

func TestProjectMemoryIsSealedPerPersonAndVersioned(t *testing.T) {
	f := newRolesFixture(t, "project-memory")
	project, err := f.database.CreateSpaceProject(f.ctx, f.crew.ID, f.space.ID, SpaceProjectInput{Name: words("Memory")})
	if err != nil {
		t.Fatal(err)
	}
	f.join(t, f.crew, project.ID, f.rest)
	name := hex.EncodeToString(bytes.Repeat([]byte{9}, 32))
	if _, err := f.database.PutProjectMemory(f.ctx, f.crew.ID, project.ID, "", f.crew.ID, "MEMORY.md", sealedLive(0, "x"), 0); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a readable file name was kept: %v", err)
	}
	if _, err := f.database.PutProjectMemory(f.ctx, f.crew.ID, project.ID, "", f.crew.ID, name, []byte("plain words"), 0); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("unsealed memory was kept: %v", err)
	}
	saved, err := f.database.PutProjectMemory(f.ctx, f.crew.ID, project.ID, "", f.crew.ID, name, sealedLive(0, "one"), 0)
	if err != nil || saved.Version != 1 {
		t.Fatalf("PutProjectMemory() = %#v, %v", saved, err)
	}
	var stale ArtifactStaleError
	if _, err := f.database.PutProjectMemory(f.ctx, f.rest.ID, project.ID, "", f.crew.ID, name, sealedLive(0, "two"), 0); !errors.As(err, &stale) {
		t.Fatalf("a write from an old version went through: %v", err)
	}
	if _, err := f.database.PutProjectMemory(f.ctx, f.rest.ID, project.ID, "", f.crew.ID, name, sealedLive(0, "two"), 1); err != nil {
		t.Fatalf("a member couldn't edit another member's folder: %v", err)
	}
	if _, err := f.database.PutProjectMemory(f.ctx, f.owner.ID, project.ID, "", f.owner.ID, name, sealedLive(0, "x"), 0); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project wrote its memory: %v", err)
	}
	files, err := f.database.ProjectMemory(f.ctx, f.rest.ID, project.ID, "")
	if err != nil || len(files) != 1 || files[0].Version != 2 {
		t.Fatalf("ProjectMemory() = %#v, %v", files, err)
	}
	if _, err := f.database.ProjectMemory(f.ctx, f.owner.ID, project.ID, ""); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("someone outside the Project read its memory: %v", err)
	}
}
