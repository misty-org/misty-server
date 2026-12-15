package db

import (
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestAgentRunCrossInstanceFramesAreScopedAndOneShot(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, user, thread := f.ctx, f.database, f.bob.ID, f.main.ID
	conns := fakeAgentConnections{"west.host": user}
	sent := f.send(t, f.bob, thread, "hello", "west.host", conns)
	steer := AgentRelay{Kind: "steer", Thread: thread, Actor: user, Connection: "west.host", Message: sent.Message.ID, Body: []byte("private steering text")}
	if err := d.RelayAgentFrame(ctx, "east", steer); err != nil {
		t.Fatal(err)
	}
	id := text(t, d, `SELECT id FROM agent_realtime_relay WHERE thread_id=$1 AND kind='steer'`, thread)
	if packet, err := d.TakeAgentFrame(ctx, "wrong", id); err != nil || len(packet.Body) != 0 {
		t.Fatalf("wrong target: %+v %v", packet, err)
	}
	if packet, err := d.TakeAgentFrame(ctx, "west", id); err != nil || string(packet.Body) != string(steer.Body) {
		t.Fatalf("target: %+v %v", packet, err)
	}
	if packet, err := d.TakeAgentFrame(ctx, "west", id); err != nil || len(packet.Body) != 0 {
		t.Fatalf("duplicate: %+v %v", packet, err)
	}
	if _, err := d.EnterDevicePresence(ctx, f.alice.ID, "dev_0b6f4f3e-8a35-4c55-9a62-5c8b7e2a1d90", "east.app", PresenceApp); err != nil {
		t.Fatal(err)
	}
	stream := AgentRelay{Kind: "stream", Thread: thread, Actor: user, Connection: "west.host", Readers: []string{f.alice.ID}, Body: []byte("event")}
	if err := d.RelayAgentFrame(ctx, "west", stream); err != nil {
		t.Fatal(err)
	}
	id = text(t, d, `SELECT id FROM agent_realtime_relay WHERE thread_id=$1 AND kind='stream'`, thread)
	if _, err := d.ReleaseAgentLease(ctx, thread, "west.host"); err != nil {
		t.Fatal(err)
	}
	if packet, err := d.TakeAgentFrame(ctx, "east", id); err == nil || len(packet.Body) != 0 {
		t.Fatal("delivered stale stream after lease release")
	}
}
