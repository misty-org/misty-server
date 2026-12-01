package db

import (
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestStartingTheDatabaseSizesItsPoolFromTheEnvironment(t *testing.T) {
	dsn := openTestDatabase(t).DSN
	for _, tc := range []struct {
		setting string
		want    int
	}{{"7", 7}, {"not a number", 50}, {"-3", 50}} {
		t.Setenv("DB_MAX_OPEN_CONNS", tc.setting)
		t.Setenv("DB_CONN_MAX_LIFETIME", "1m")
		started := &Database{DSN: dsn}
		if err := started.Start(); err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		if got := started.Conn.Stats().MaxOpenConnections; got != tc.want {
			t.Errorf("DB_MAX_OPEN_CONNS=%q gives %d open connections, want %d", tc.setting, got, tc.want)
		}
		started.Stop()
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
