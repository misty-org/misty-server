package db

import (
	"encoding/json"
	"maps"
	"testing"
	"time"
)

const testBotDevice = "dev_mac"

// cardSnapshot makes what a computer sends: the limits stand both on the Bot and on its signed card.
func cardSnapshot(t *testing.T, card map[string]any) BotCardSnapshot {
	t.Helper()
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	return BotCardSnapshot{
		DefaultDeviceID: card["default_device_id"].(string), PermissionMode: card["permission_mode"].(string),
		DailyMinutesLimit: card["daily_minutes_limit"].(int), DailyUSDLimitCents: card["daily_usd_limit_cents"].(int), CardJSON: raw,
	}
}

func botWithCard(t *testing.T, card map[string]any) *OwnerBot {
	t.Helper()
	snapshot := cardSnapshot(t, card)
	return &OwnerBot{
		DefaultDeviceID: snapshot.DefaultDeviceID, PermissionMode: snapshot.PermissionMode, DailyMinutesLimit: snapshot.DailyMinutesLimit,
		DailyUSDLimitCents: snapshot.DailyUSDLimitCents, CardJSON: snapshot.CardJSON,
	}
}

func cardWith(card map[string]any, part string, value any) map[string]any {
	changed := maps.Clone(card)
	changed[part] = value
	return changed
}

func TestANewBotIsHeldAgainstTheStartingCard(t *testing.T) {
	first := map[string]any{
		"job": "Help", "manner": "Short", "provider": "codex", "model": "x", "permission_mode": "bypass", "daily_minutes_limit": 60,
		"daily_usd_limit_cents": 500, "default_device_id": testBotDevice, "allowed_spaces": []string{}, "allowed_projects": []string{},
		"sites": []any{}, "approved_actions": []string{}, "open_web_enabled": false,
	}
	if BotCardRaisesPower(nil, cardSnapshot(t, first)) {
		t.Error("the starting card itself raised power")
	}
	for _, tc := range []struct {
		part   string
		value  any
		raises bool
	}{
		{"daily_minutes_limit", 30, false},
		{"daily_usd_limit_cents", 100, false},
		{"allowed_spaces", []string{"sp_1"}, false},
		{"daily_minutes_limit", 61, true},
		{"daily_usd_limit_cents", 501, true},
		{"daily_usd_limit_cents", 0, true}, // Zero is no limit.
		{"permission_mode", "approved_ahead", false},
		{"permission_mode", "ask", false},
		{"permission_mode", "anything", true},
		{"open_web_enabled", true, true},
		{"command_line_enabled", true, true},
		{"own_computer", true, true},
		{"allowed_projects", []string{"/work/shop"}, true},
		{"allowed_network_hosts", []string{"a.example"}, true},
		{"approved_actions", []string{"command.run"}, true},
		{"sites", []any{map[string]any{"origin": "https://a.example"}}, true},
		{"something_new", true, true},
	} {
		if got := BotCardRaisesPower(nil, cardSnapshot(t, cardWith(first, tc.part, tc.value))); got != tc.raises {
			t.Errorf("a new Bot with %s %v raises power: %v, want %v", tc.part, tc.value, got, tc.raises)
		}
	}
}

func TestWhatAddsToABotsPower(t *testing.T) {
	card := map[string]any{
		"job": "Help", "provider": "claude", "model": "a", "permission_mode": "approved_ahead", "daily_minutes_limit": 90,
		"daily_usd_limit_cents": 400, "default_device_id": testBotDevice, "usual_space_id": "sp_1", "allowed_spaces": []string{"sp_1", "sp_2"},
		"allowed_projects": []string{"/work/shop", "team_web", "team_ops"}, "command_line_enabled": true,
		"sites": []any{map[string]any{"origin": "https://a.example", "click_allowed": true}, map[string]any{"origin": "https://b.example"}},
	}
	for _, tc := range []struct {
		part   string
		value  any
		raises bool
	}{
		{"job", "Something else", false},
		{"manner", "Friendly", false},
		{"provider", "codex", false},
		{"model", "b", false},
		{"usual_space_id", "sp_9", false},
		{"automations_summary", []string{"Every day"}, false},
		{"permission_mode", "ask", false},
		{"daily_minutes_limit", 30, false},
		{"daily_usd_limit_cents", 399, false},
		{"allowed_spaces", []string{"sp_1"}, false},
		{"allowed_projects", []string{"/work/shop", "team_web"}, false},
		{"allowed_projects", []string{"team_ops"}, false},
		{"command_line_enabled", false, false},
		{"sites", []any{map[string]any{"origin": "https://A.example"}}, false},
		{"permission_mode", "bypass", true},
		{"permission_mode", "anything", true},
		{"daily_minutes_limit", 91, true},
		{"daily_usd_limit_cents", 401, true},
		{"daily_usd_limit_cents", 0, true},
		{"default_device_id", "dev_other", true},
		{"allowed_spaces", []string{}, true}, // Every Space.
		{"allowed_spaces", []string{"sp_1", "sp_3"}, true},
		{"allowed_projects", []string{"/work/shop"}, true}, // Every team.
		{"allowed_projects", nil, true},
		{"allowed_projects", []string{"team_web", "team_other"}, true},
		{"sites", []any{map[string]any{"origin": "https://b.example", "click_allowed": true}}, true},
		{"sites", []any{map[string]any{"origin": "https://c.example"}}, true},
		{"Command_Line_Enabled", true, true}, // Not the part it looks like.
	} {
		if got := BotCardRaisesPower(botWithCard(t, card), cardSnapshot(t, cardWith(card, tc.part, tc.value))); got != tc.raises {
			t.Errorf("%s %v raises power: %v, want %v", tc.part, tc.value, got, tc.raises)
		}
	}
}

func TestTurningABotsOwnComputerOnOrOffRaisesPower(t *testing.T) {
	without := map[string]any{"permission_mode": "ask", "daily_minutes_limit": 60, "daily_usd_limit_cents": 500, "default_device_id": testBotDevice}
	with := cardWith(without, "own_computer", true)
	for _, tc := range []struct {
		name         string
		before, next map[string]any
		raises       bool
	}{
		{"on", without, with, true},
		{"off", with, cardWith(with, "own_computer", false), true}, // Its commands run on the owner's computer again.
		{"left out", with, without, true},
		{"still on", with, cardWith(with, "job", "Help"), false},
		{"still off", without, cardWith(without, "own_computer", false), false},
	} {
		if got := BotCardRaisesPower(botWithCard(t, tc.before), cardSnapshot(t, tc.next)); got != tc.raises {
			t.Errorf("own computer %s raises power: %v, want %v", tc.name, got, tc.raises)
		}
	}
}

func TestNoDollarLimitIsTheMostABotCanHave(t *testing.T) {
	card := map[string]any{"permission_mode": "ask", "daily_minutes_limit": 60, "daily_usd_limit_cents": 0, "default_device_id": testBotDevice}
	free := botWithCard(t, card)
	for _, cents := range []int{0, 1, 500, 1000000} {
		if BotCardRaisesPower(free, cardSnapshot(t, cardWith(card, "daily_usd_limit_cents", cents))) {
			t.Errorf("going from no limit to %d cents raised power", cents)
		}
	}
	// The signed card and the Bot are held to it separately, so neither can say one thing and mean another.
	held := botWithCard(t, cardWith(card, "daily_usd_limit_cents", 500))
	onlyBot := cardSnapshot(t, cardWith(card, "daily_usd_limit_cents", 500))
	onlyBot.DailyUSDLimitCents = 0
	onlyCard := cardSnapshot(t, card)
	onlyCard.DailyUSDLimitCents = 500
	if !BotCardRaisesPower(held, onlyBot) || !BotCardRaisesPower(held, onlyCard) {
		t.Error("taking the dollar limit away in one place didn't raise power")
	}
}

func TestTurningABotBackOnRaisesPower(t *testing.T) {
	card := map[string]any{"permission_mode": "ask", "daily_minutes_limit": 60, "daily_usd_limit_cents": 500, "default_device_id": testBotDevice}
	next := cardSnapshot(t, card)
	bot := botWithCard(t, card)
	bot.RequiresReconfirm = true
	if !BotCardRaisesPower(bot, next) {
		t.Error("confirming a Bot again didn't raise power")
	}
	bot = botWithCard(t, card)
	off := time.Now()
	bot.DisabledAt = &off
	if !BotCardRaisesPower(bot, next) {
		t.Error("turning a Bot on didn't raise power")
	}
	next.Disabled = true
	if BotCardRaisesPower(bot, next) {
		t.Error("a Bot that stays off raised power")
	}
}
