package db

import (
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestStartingTheDatabaseSizesItsPool(t *testing.T) {
	started := &Database{DSN: openTestDatabase(t).DSN}
	if err := started.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer started.Stop()
	if got := started.Conn.Stats().MaxOpenConnections; got != 50 {
		t.Errorf("the pool holds %d open connections, want 50", got)
	}
}

func TestStartingWithoutAReachableDatabaseFails(t *testing.T) {
	unreachable := &Database{DSN: "host=127.0.0.1 port=1 user=nobody dbname=nothing sslmode=disable connect_timeout=2"}
	if err := unreachable.Start(); err == nil {
		unreachable.Stop()
		t.Fatal("Start() succeeded with no database to reach")
	}
	if unreachable.Conn != nil {
		t.Fatal("a failed start left a connection behind")
	}
}
