package db

import "testing"

func TestConnectionPoolSettingsFromEnv(t *testing.T) {
	t.Run("defaults when unset", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "")
		t.Setenv("DB_MAX_IDLE_CONNS", "")
		open, idle, err := ConnectionPoolSettingsFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if open != 50 || idle != 25 {
			t.Fatalf("got (%d, %d), want (50, 25)", open, idle)
		}
	})

	t.Run("idle defaults to min(25, maxOpen)", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "12")
		t.Setenv("DB_MAX_IDLE_CONNS", "")
		open, idle, err := ConnectionPoolSettingsFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if open != 12 || idle != 12 {
			t.Fatalf("got (%d, %d), want (12, 12)", open, idle)
		}
	})

	t.Run("explicit valid bounds and idle clamp", func(t *testing.T) {
		t.Setenv("DB_MAX_OPEN_CONNS", "200")
		t.Setenv("DB_MAX_IDLE_CONNS", "40")
		open, idle, err := ConnectionPoolSettingsFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if open != 200 || idle != 40 {
			t.Fatalf("got (%d, %d), want (200, 40)", open, idle)
		}

		t.Setenv("DB_MAX_OPEN_CONNS", "10")
		t.Setenv("DB_MAX_IDLE_CONNS", "25")
		open, idle, err = ConnectionPoolSettingsFromEnv()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if open != 10 || idle != 10 {
			t.Fatalf("clamped got (%d, %d), want (10, 10)", open, idle)
		}
	})

	t.Run("rejects invalid open values", func(t *testing.T) {
		for _, bad := range []string{"0", "4", "201", "-5", "abc"} {
			t.Setenv("DB_MAX_OPEN_CONNS", bad)
			t.Setenv("DB_MAX_IDLE_CONNS", "")
			if _, _, err := ConnectionPoolSettingsFromEnv(); err == nil {
				t.Fatalf("DB_MAX_OPEN_CONNS=%q unexpectedly succeeded", bad)
			}
		}
	})

	t.Run("rejects invalid idle values", func(t *testing.T) {
		for _, bad := range []string{"-1", "abc"} {
			t.Setenv("DB_MAX_OPEN_CONNS", "50")
			t.Setenv("DB_MAX_IDLE_CONNS", bad)
			if _, _, err := ConnectionPoolSettingsFromEnv(); err == nil {
				t.Fatalf("DB_MAX_IDLE_CONNS=%q unexpectedly succeeded", bad)
			}
		}
	})
}
