package db

import "testing"

func TestSpaceScheduleConfigVersion(t *testing.T) {
	initial := SpaceSchedule{ID: "id", SpaceID: "space", CreatedBy: "actor", ConversationID: "channel", Target: "device", Name: "custom", Prompt: "review", Schedule: "@daily", Enabled: true}
	version := initial.configVersion()
	if len(version) != 64 {
		t.Fatalf("invalid config version %q", version)
	}
	for field, change := range map[string]func(*SpaceSchedule){
		"id":      func(s *SpaceSchedule) { s.ID += "x" },
		"space":   func(s *SpaceSchedule) { s.SpaceID += "x" },
		"actor":   func(s *SpaceSchedule) { s.CreatedBy += "x" },
		"channel": func(s *SpaceSchedule) { s.ConversationID += "x" },
		"device":  func(s *SpaceSchedule) { s.Target += "x" },
		"name":    func(s *SpaceSchedule) { s.Name += "x" },
		"prompt":  func(s *SpaceSchedule) { s.Prompt += "x" },
		"cadence": func(s *SpaceSchedule) { s.Schedule = "@hourly" },
		"enabled": func(s *SpaceSchedule) { s.Enabled = false },
	} {
		next := initial
		change(&next)
		if next.configVersion() == version {
			t.Errorf("%s absent from reviewed config", field)
		}
	}
	initial.LastStatus = "ok"
	initial.UpdatedAt = initial.UpdatedAt.Add(1)
	initial.LastRunAt = &initial.UpdatedAt
	initial.NextRunAt = &initial.CreatedAt
	if initial.configVersion() != version {
		t.Fatal("history changed config version")
	}
}
