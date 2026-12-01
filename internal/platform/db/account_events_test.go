package db

import "testing"

func TestAccountEventIsolationAndOverflow(t *testing.T) {
	a, b := make(chan AccountEvent, 1), make(chan AccountEvent, 1)
	hub := accountEventHub{}
	hub.subscribe(a, "a")
	hub.subscribe(b, "b")
	hub.publish(AccountEvent{UserID: "a", Topic: "runs", ID: "private"})
	if len(b) != 0 {
		t.Fatal("cross-account event")
	}
	hub.publish(AccountEvent{UserID: "a", Topic: "runs", ID: "new"})
	if event := <-a; event.Topic != "reset" {
		t.Fatalf("overflow must reconcile: %+v", event)
	}
	hub.publish(AccountEvent{Topic: "reset"})
	if len(a) != 1 || len(b) != 1 {
		t.Fatal("database reconnect must reset every subscriber")
	}
}
