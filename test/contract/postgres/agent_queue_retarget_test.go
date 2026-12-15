package db

import (
	"bytes"
	"errors"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestRetargetQueuedPhoneRunKeepsIdentityAndRevokesOldTarget(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, user, space, channel, thread := f.ctx, f.database, f.bob.ID, f.space.ID, f.channel.ID, f.main.ID
	first, second, phone := testDevice(1), testDevice(2), testDevice(3)
	conns := fakeAgentConnections{"i.first": user, "i.second": user}
	for conn, device := range map[string]AccountDevice{"i.first": first, "i.second": second} {
		if _, err := d.HelloAccountDevice(ctx, user, "", device); err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetDeviceRemoteControl(ctx, user, device.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := d.EnterDevicePresence(ctx, user, device.ID, conn, PresenceHost); err != nil {
			t.Fatal(err)
		}
		if _, _, err := d.SetDeviceReadiness(ctx, conn, user, []string{"claude"}); err != nil {
			t.Fatal(err)
		}
	}
	sent, err := d.SendAgentThreadMessage(ctx, user, space, channel, thread, AgentSend{Body: bodyFor("Check the working folder"), ClientNonce: "retarget-queued", HostOnly: true, SenderDevice: phone.ID, Target: first.ID}, conns)
	if err != nil || sent.Queued == nil {
		t.Fatalf("queue: %+v %v", sent, err)
	}
	original := sent.Queued
	move := func(actor, id string) (*AgentQueueEntry, error) {
		return d.RetargetAgentQueueEntry(ctx, actor, space, channel, thread, original.ID, phone.ID, id, conns)
	}
	if _, err = move(f.alice.ID, second.ID); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("non-sender retarget: %v", err)
	}
	if _, err = d.SetDeviceRemoteControl(ctx, user, second.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err = move(user, second.ID); !errors.Is(err, ErrRemoteControlOff) {
		t.Fatalf("disabled target: %v", err)
	}
	if _, err = d.SetDeviceRemoteControl(ctx, user, second.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = move(user, ""); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("cleared required host: %v", err)
	}
	if _, _, err = d.SetDeviceReadiness(ctx, "i.second", user, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err = move(user, second.ID); !errors.Is(err, ErrAgentEngineNotReady) {
		t.Fatalf("wrong provider on host: %v", err)
	}
	if _, _, err = d.SetDeviceReadiness(ctx, "i.second", user, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	// Explicit retry on the existing computer, then explicit transfer to another.
	for _, id := range []string{first.ID, second.ID} {
		moved, err := move(user, id)
		if err != nil || moved == nil || moved.ID != original.ID || moved.SenderUserID != user || moved.ClientNonce != original.ClientNonce || moved.Position != original.Position || !bytes.Equal(moved.Body, original.Body) || !moved.Pinned || !moved.HostOnly || moved.Target == nil || *moved.Target != id || moved.TargetUserID == nil || *moved.TargetUserID != user {
			t.Fatalf("retarget changed queue identity or scope: %+v %v", moved, err)
		}
	}
	claim := func(conn string) (AgentSent, error) {
		return d.ClaimAgentQueueEntry(ctx, user, space, channel, thread, original.ID, AgentClaim{ConnectionID: conn}, conns)
	}
	if _, err = claim("i.first"); !errors.Is(err, ErrAgentOtherDevice) {
		t.Fatalf("previous host claimed retargeted message: %v", err)
	}
	if held, err := claim("i.second"); err != nil || !held.Lease || held.Message == nil {
		t.Fatalf("selected host failed to claim: %+v %v", held, err)
	}
	if _, err = move(user, first.ID); !errors.Is(err, ErrSpaceNotFound) {
		t.Fatalf("retargeted a started message: %v", err)
	}
}
