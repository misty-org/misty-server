package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func testCalendarSettingsUTC() CalendarSettings {
	return CalendarSettings{
		OwnerUserID: "usr_1",
		Timezone:    "UTC",
		UsableHours: []UsableHoursWindow{
			{Day: 1, Start: "09:00", End: "12:00"}, // Mon: 180 min
			{Day: 2, Start: "09:00", End: "12:00"}, // Tue: 180 min
		},
		MaxSessionMinutes:     90,
		ReminderMinutesBefore: 15,
	}
}

func TestCalendarShortfallMath(t *testing.T) {
	settings := testCalendarSettingsUTC()
	// Monday 2026-12-28 09:00 UTC
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	dueAt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) // Tue 12:00 -> 360 total usable min

	// Overlapping work_sessions: [09:00..10:30] (90m) and [10:00..11:00] (60m) -> union is 120m, NOT 150m!
	s1Start, s1End := now, now.Add(90*time.Minute)
	s2Start, s2End := now.Add(60*time.Minute), now.Add(120*time.Minute)
	// Fixed busy event on Tuesday: [09:00..11:00] (120m)
	evStart := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	evEnd := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	// Remaining free usable time: Mon 11:00-12:00 (60m) + Tue 11:00-12:00 (60m) = 120m.
	// Due item needs 300m total: 120m planned -> 180m unplanned -> 120m free -> 60m shortfall!
	events := []CalendarEvent{
		{ID: "due_1", Kind: "due_item", Title: "Lab report", DueAt: &dueAt, EstimatedMinutes: 300},
		{ID: "ws_1", Kind: "work_session", Title: "Part 1", LinkedDueID: "due_1", StartAt: &s1Start, EndAt: &s1End},
		{ID: "ws_2", Kind: "work_session", Title: "Part 2", LinkedDueID: "due_1", StartAt: &s2Start, EndAt: &s2End},
		{ID: "ev_1", Kind: "event", Title: "Lecture", StartAt: &evStart, EndAt: &evEnd},
	}

	got := CalculateShortfalls(now, settings, events)
	if len(got) != 1 {
		t.Fatalf("shortfalls len = %d, want 1", len(got))
	}
	sf := got[0]
	if sf.PlannedMinutes != 120 {
		t.Errorf("PlannedMinutes = %d, want 120 (overlapping sessions must not double-count)", sf.PlannedMinutes)
	}
	if sf.UnplannedMinutes != 180 {
		t.Errorf("UnplannedMinutes = %d, want 180", sf.UnplannedMinutes)
	}
	if sf.FreeUsableMinutes != 120 {
		t.Errorf("FreeUsableMinutes = %d, want 120", sf.FreeUsableMinutes)
	}
	if sf.ShortfallMinutes != 60 || sf.Fits {
		t.Errorf("ShortfallMinutes=%d Fits=%v, want 60 / false", sf.ShortfallMinutes, sf.Fits)
	}

	// If estimated minutes is 240 (120 planned + 120 free), it fits with zero shortfall.
	events[0].EstimatedMinutes = 240
	gotFit := CalculateShortfalls(now, settings, events)
	if gotFit[0].ShortfallMinutes != 0 || !gotFit[0].Fits {
		t.Errorf("expected exact fit, got %+v", gotFit[0])
	}
}

func TestCalendarMissedSessionRescheduling(t *testing.T) {
	settings := testCalendarSettingsUTC()
	// Monday 2026-12-28 10:30 UTC (after missed 09:00..10:00 session)
	now := time.Date(2026, 12, 28, 10, 30, 0, 0, time.UTC)
	oldStart := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	oldEnd := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	dueAt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	// Busy Monday 10:30..11:30 -> only 30m left Monday, so 60m session must move to Tuesday 09:00..10:00!
	busy := []TimeInterval{{Start: now, End: now.Add(60 * time.Minute)}}

	botSession := CalendarEvent{
		ID: "ws_bot", Kind: "work_session", Title: "Draft section",
		StartAt: &oldStart, EndAt: &oldEnd, CreatedByKind: "bot", CreatedByBotID: "bot_1",
	}
	dec := PlanMissedSessionReschedule(now, settings, botSession, &dueAt, busy)
	wantStart := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if dec.Action != "move" || dec.NewStart == nil || !dec.NewStart.Equal(wantStart) || !dec.NewEnd.Equal(wantEnd) {
		t.Fatalf("untouched bot session decision = %+v, want move to %s..%s", dec, wantStart, wantEnd)
	}
	if dec.MovedNote == "" {
		t.Error("expected moved note on auto-rescheduled bot session")
	}

	// If Tuesday is also busy, untouched bot session becomes unscheduled with clear reason.
	busyFull := append(busy, TimeInterval{
		Start: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC),
	})
	decFull := PlanMissedSessionReschedule(now, settings, botSession, &dueAt, busyFull)
	if decFull.Action != "unscheduled" || decFull.UnscheduledReason != "Doesn't fit before due date" {
		t.Fatalf("full calendar decision = %+v, want unscheduled", decFull)
	}

	// Owner-touched Bot session MUST produce a suggestion, never an automatic move!
	touched := oldStart.Add(5 * time.Minute)
	botSession.OwnerTouchedAt = &touched
	decTouched := PlanMissedSessionReschedule(now, settings, botSession, &dueAt, busy)
	if decTouched.Action != "suggest" || decTouched.NewStart == nil || !decTouched.NewStart.Equal(wantStart) {
		t.Fatalf("owner-touched session decision = %+v, want suggest", decTouched)
	}

	// Owner-created session also MUST produce a suggestion, never an automatic move.
	ownerSession := CalendarEvent{
		ID: "ws_owner", Kind: "work_session", Title: "My block",
		StartAt: &oldStart, EndAt: &oldEnd, CreatedByKind: "owner",
	}
	decOwner := PlanMissedSessionReschedule(now, settings, ownerSession, &dueAt, busy)
	if decOwner.Action != "suggest" {
		t.Fatalf("owner-created session decision = %+v, want suggest", decOwner)
	}

	// Ownership guard helper checks.
	if BotOwnsUntouchedWorkSession(&ownerSession, "bot_1") {
		t.Error("bot must not own owner-created session")
	}
	if BotOwnsUntouchedWorkSession(&botSession, "bot_1") {
		t.Error("bot must not own owner-touched session")
	}
	botSession.OwnerTouchedAt = nil
	if !BotOwnsUntouchedWorkSession(&botSession, "bot_1") {
		t.Error("bot should own its untouched work_session")
	}
	if BotOwnsUntouchedWorkSession(&botSession, "bot_2") {
		t.Error("another bot must not own bot_1's session")
	}
}

func TestAutomationSingleClaimAndFailureDisable(t *testing.T) {
	t1 := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)

	if err := EvaluateAutomationClaim("dev_a", "dev_a", false, nil, t1); !errors.Is(err, ErrAutomationDisabled) {
		t.Errorf("disabled claim = %v, want ErrAutomationDisabled", err)
	}
	if err := EvaluateAutomationClaim("dev_a", "dev_b", true, nil, t1); !errors.Is(err, ErrAutomationWrongDevice) {
		t.Errorf("wrong device claim = %v, want ErrAutomationWrongDevice", err)
	}
	if err := EvaluateAutomationClaim("dev_a", "dev_a", true, nil, t1); err != nil {
		t.Errorf("first valid claim failed: %v", err)
	}
	if err := EvaluateAutomationClaim("dev_a", "dev_a", true, &t1, t1); !errors.Is(err, ErrAutomationAlreadyClaimed) {
		t.Errorf("duplicate scheduled_for claim = %v, want ErrAutomationAlreadyClaimed", err)
	}
	if err := EvaluateAutomationClaim("dev_a", "dev_a", true, &t2, t1); !errors.Is(err, ErrAutomationAlreadyClaimed) {
		t.Errorf("older scheduled_for claim = %v, want ErrAutomationAlreadyClaimed", err)
	}
	if err := EvaluateAutomationClaim("dev_a", "dev_a", true, &t1, t2); err != nil {
		t.Errorf("later scheduled_for claim failed: %v", err)
	}

	// 5-failure auto-disable rule & reset on success.
	failures := 0
	for i := 1; i <= 4; i++ {
		var disabled bool
		failures, disabled = NextAutomationFailureState(failures, "failed")
		if failures != i || disabled {
			t.Fatalf("failure %d: got (%d, %v), want (%d, false)", i, failures, disabled, i)
		}
	}
	failures, disabled := NextAutomationFailureState(failures, "failed")
	if failures != 5 || !disabled {
		t.Fatalf("5th failure: got (%d, %v), want (5, true)", failures, disabled)
	}
	if reset, dis := NextAutomationFailureState(4, "quiet"); reset != 0 || dis {
		t.Fatalf("quiet run after failures: got (%d, %v), want (0, false)", reset, dis)
	}

	// Script SHA-256 pinning is canonical across whitespace and sensitive to tool changes.
	shaA, _, err := ComputeAutomationScriptSHA256("echo hi", json.RawMessage(`["web.fetch", "calendar.read"]`))
	if err != nil {
		t.Fatal(err)
	}
	shaB, _, err := ComputeAutomationScriptSHA256("echo hi", json.RawMessage(`["web.fetch","calendar.read"]`))
	if err != nil {
		t.Fatal(err)
	}
	shaDiffTool, _, err := ComputeAutomationScriptSHA256("echo hi", json.RawMessage(`["web.fetch","files.write"]`))
	if err != nil {
		t.Fatal(err)
	}
	if shaA != shaB {
		t.Errorf("expected canonical tools hash match: %s vs %s", shaA, shaB)
	}
	if shaA == shaDiffTool {
		t.Error("expected different tools to produce different SHA-256")
	}
}

func TestBotCardDelegationAndOfflineBranchSplitting(t *testing.T) {
	cur := &OwnerBot{
		Provider:           "claude",
		Model:              "sonnet",
		Instructions:       "Be helpful.",
		PermissionMode:     "approved_ahead",
		DailyMinutesLimit:  120,
		DailyUSDLimitCents: 500,
		CardJSON:           json.RawMessage(`{"tools":["read","write"],"spaces":["spc_1","spc_2"]}`),
	}

	// Lowering powers does NOT require re-signing.
	lowered := BotCardSnapshot{
		Provider:           "claude",
		Model:              "sonnet",
		Instructions:       "Be helpful.",
		PermissionMode:     "ask",
		DailyMinutesLimit:  60,
		DailyUSDLimitCents: 200,
		CardJSON:           json.RawMessage(`{"tools":["read"],"spaces":["spc_1"]}`),
		Disabled:           true,
	}
	if BotCardRaisesPower(cur, lowered) {
		t.Error("lowering powers should not be flagged as raising power")
	}

	// Raising permission mode requires signature.
	raisedMode := lowered
	raisedMode.Disabled = false
	raisedMode.PermissionMode = "bypass"
	if !BotCardRaisesPower(cur, raisedMode) {
		t.Error("raising permission_mode must require signature")
	}

	// Adding a tool in card_json requires signature.
	addedTool := BotCardSnapshot{
		Provider: "claude", Model: "sonnet", Instructions: "Be helpful.",
		PermissionMode: "approved_ahead", DailyMinutesLimit: 120, DailyUSDLimitCents: 500,
		CardJSON: json.RawMessage(`{"tools":["read","write","shell"],"spaces":["spc_1"]}`),
	}
	if !BotCardRaisesPower(cur, addedTool) {
		t.Error("adding a tool in card_json must require signature")
	}

	// Re-confirming a Bot requires signature.
	cur.RequiresReconfirm = true
	reconfirm := BotCardSnapshot{
		Provider: "claude", Model: "sonnet", Instructions: "Be helpful.",
		PermissionMode: "approved_ahead", DailyMinutesLimit: 120, DailyUSDLimitCents: 500,
		CardJSON: cur.CardJSON, RequiresReconfirm: false,
	}
	if !BotCardRaisesPower(cur, reconfirm) {
		t.Error("clearing requires_reconfirm must require signature")
	}

	// Turning has_command_line from false -> true raises power; true -> false does not.
	cur.RequiresReconfirm = false
	cur.CardJSON = json.RawMessage(`{"allowed_spaces":["spc_1"],"has_command_line":false,"permission_mode":"approved_ahead"}`)
	if !BotCardRaisesPower(cur, BotCardSnapshot{
		Provider: "claude", Model: "sonnet", Instructions: "Be helpful.",
		PermissionMode: "approved_ahead", DailyMinutesLimit: 120, DailyUSDLimitCents: 500,
		CardJSON: json.RawMessage(`{"allowed_spaces":["spc_1"],"has_command_line":true,"permission_mode":"approved_ahead"}`),
	}) {
		t.Error("turning has_command_line from false to true must raise power")
	}
	if BotCardRaisesPower(cur, BotCardSnapshot{
		Provider: "claude", Model: "sonnet", Instructions: "Be helpful.",
		PermissionMode: "ask", DailyMinutesLimit: 60, DailyUSDLimitCents: 250,
		CardJSON: json.RawMessage(`{"allowed_spaces":[],"has_command_line":false,"permission_mode":"ask"}`),
	}) {
		t.Error("downgrading permission_mode and clearing allowed_spaces must not raise power")
	}

	// Depth-1 Bot delegation guard.
	if err := ValidateDelegationDepth("delegate", ""); err != nil {
		t.Errorf("depth-0 delegation should succeed, got %v", err)
	}
	if err := ValidateDelegationDepth("delegate", "bjob_parent"); !errors.Is(err, ErrBotDelegationDepth) {
		t.Errorf("depth-2 delegation = %v, want ErrBotDelegationDepth", err)
	}
	if err := ValidateDelegationDepth("ask", "bjob_parent"); err != nil {
		t.Errorf("ask exchange from child job should be allowed, got %v", err)
	}
	if mode := EffectiveBotExchangeMode("bypass", "ask"); mode != "ask" {
		t.Errorf("EffectiveBotExchangeMode = %q, want ask", mode)
	}

	// Offline branch splitting detection & canonical title.
	children := map[string]string{"turn_1": "turn_2a"}
	if DetectParentDivergence(children, "turn_1", "turn_2a") {
		t.Error("idempotent retry of same child turn must not diverge")
	}
	if !DetectParentDivergence(children, "turn_1", "turn_2b") {
		t.Error("second different child of turn_1 must trigger offline divergence")
	}
	if title := OfflineForkTitle("MacBook Air"); title != "Continued offline on MacBook Air" {
		t.Errorf("OfflineForkTitle = %q", title)
	}

	// Owner-only Bot attribution stripping on artifact versions.
	v := ArtifactVersion{SavedByUserID: "usr_alice", ActorBotID: "bot_1", ActorRunID: "job_1"}
	stripForeignArtifactBotAttribution(&v, "usr_alice")
	if v.ActorBotID != "bot_1" || v.ActorRunID != "job_1" {
		t.Error("owner must still see own Bot attribution")
	}
	stripForeignArtifactBotAttribution(&v, "usr_bob")
	if v.ActorBotID != "" || v.ActorRunID != "" {
		t.Errorf("teammate must NOT see Bot attribution, got %+v", v)
	}
}

func TestCalendarRepeatSkipsDaysTakenOutOfIt(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Monday 2026-03-02 at 21:00, which is Tuesday in UTC. The clocks change on Sunday the 8th.
	start := time.Date(2026, 3, 2, 21, 0, 0, 0, loc)
	end := start.Add(time.Hour)
	ev := CalendarEvent{
		ID: "ev", Kind: "event", Title: "Practice", StartAt: &start, EndAt: &end,
		RecurrenceJSON: []byte(`{"freq":"weekly","interval":1,"by_weekday":[1,3],"skip":["2026-03-04"]}`),
	}
	got := []string{}
	for _, occ := range ExpandCalendarRecurrence(ev, start, time.Date(2026, 3, 12, 0, 0, 0, 0, loc), loc) {
		got = append(got, occ.StartAt.In(loc).Format("2006-01-02 15:04"))
	}
	want := "2026-03-02 21:00, 2026-03-09 21:00, 2026-03-11 21:00"
	if strings.Join(got, ", ") != want {
		t.Errorf("occurrences = %s, want %s", strings.Join(got, ", "), want)
	}
}
