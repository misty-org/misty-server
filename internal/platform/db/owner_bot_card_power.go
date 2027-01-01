package db

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/misty-org/misty-server/internal/permit"
)

// knownCardParts are the parts of a card the comparison below understands. A part it doesn't know could be a power.
var knownCardParts = []string{"job", "manner", "provider", "model", "usual_space_id", "allowed_spaces", "allowed_projects", "sites",
	"open_web_enabled", "open_web_search_engine", "command_line_enabled", "allowed_network_hosts", "approved_actions", "permission_mode",
	"daily_minutes_limit", "daily_usd_limit_cents", "default_device_id", "automations_summary", "allowed_mcp_servers", "own_computer"}

// BotCardSnapshot is what a Bot's card and the Bot itself say it may do.
type BotCardSnapshot struct {
	DefaultDeviceID    string
	PermissionMode     string
	DailyMinutesLimit  int
	DailyUSDLimitCents int
	CardJSON           json.RawMessage
	RequiresReconfirm  bool
	Disabled           bool
}

// botPowers are the parts of a card that let a Bot do things. A limit of zero is no limit.
type botPowers struct {
	DefaultDeviceID     string   `json:"default_device_id"`
	PermissionMode      string   `json:"permission_mode"`
	DailyMinutesLimit   int      `json:"daily_minutes_limit"`
	DailyUSDLimitCents  int      `json:"daily_usd_limit_cents"`
	OpenWebEnabled      bool     `json:"open_web_enabled"`
	CommandLineEnabled  bool     `json:"command_line_enabled"`
	OwnComputer         bool     `json:"own_computer"`
	AllowedSpaces       []string `json:"allowed_spaces"`
	AllowedProjects     []string `json:"allowed_projects"`
	AllowedNetworkHosts []string `json:"allowed_network_hosts"`
	ApprovedActions     []string `json:"approved_actions"`
	AllowedMcpServers   []string `json:"allowed_mcp_servers"`
	Sites               []struct {
		Origin       string `json:"origin"`
		ClickAllowed bool   `json:"click_allowed"`
	} `json:"sites"`
}

// startingBotCard is what every new Bot has: Full access on its one computer, with no folder, command or website on its
// card yet. Giving a Bot that already exists a freer mode still raises its power.
func startingBotCard(deviceID string) BotCardSnapshot {
	return BotCardSnapshot{DefaultDeviceID: deviceID, PermissionMode: "bypass", DailyMinutesLimit: defaultBotDailyMinutes, DailyUSDLimitCents: defaultBotDailyUSDCents}
}

// BotCardRaisesPower says whether a card lets a Bot do more than before, which takes the key behind its owner's
// fingerprint. A new Bot is held against the starting card. The app's screens and its background program compare cards
// the same way.
func BotCardRaisesPower(cur *OwnerBot, next BotCardSnapshot) bool {
	before := startingBotCard(next.DefaultDeviceID)
	if cur != nil {
		if (cur.RequiresReconfirm && !next.RequiresReconfirm) || (cur.DisabledAt != nil && !next.Disabled) {
			return true
		}
		before = BotCardSnapshot{DefaultDeviceID: cur.DefaultDeviceID, PermissionMode: cur.PermissionMode, DailyMinutesLimit: cur.DailyMinutesLimit,
			DailyUSDLimitCents: cur.DailyUSDLimitCents, CardJSON: cur.CardJSON}
	}
	if next.limits().adds(before.limits()) || hasNewUnknownPart(next.CardJSON, before.CardJSON) {
		return true
	}
	allowed, okBefore := before.powers()
	wanted, okNext := next.powers()
	return !okBefore || !okNext || wanted.adds(allowed)
}

// limits are the powers the Bot itself has, beside those on its card.
func (s BotCardSnapshot) limits() botPowers {
	return botPowers{DefaultDeviceID: s.DefaultDeviceID, PermissionMode: s.PermissionMode, DailyMinutesLimit: s.DailyMinutesLimit,
		DailyUSDLimitCents: s.DailyUSDLimitCents}
}

// powers are what the card allows. What it leaves out comes from the Bot.
func (s BotCardSnapshot) powers() (botPowers, bool) {
	powers := s.limits()
	if len(bytes.TrimSpace(s.CardJSON)) == 0 {
		powers.AllowedSpaces = []string{everySpace}
		return powers, true
	}
	return powers, json.Unmarshal(s.CardJSON, &powers) == nil
}

// everySpace on a card's list is every Space its owner is in.
const everySpace = "*"

// spaces are those the card reaches. Cards signed before there was a word for every Space have an empty list instead. A
// card that lost its list reaches none.
func (p botPowers) spaces() permit.Only {
	if p.AllowedSpaces != nil && len(p.AllowedSpaces) == 0 || slices.Contains(p.AllowedSpaces, everySpace) {
		return permit.Only{Any: true}
	}
	return permit.Only{These: p.AllowedSpaces}
}

func (p botPowers) adds(before botPowers) bool {
	if !validBotPermissionMode(p.PermissionMode) || !validBotPermissionMode(before.PermissionMode) ||
		permit.ParseMode(p.PermissionMode).Freer(permit.ParseMode(before.PermissionMode)) ||
		(p.DefaultDeviceID != "" && p.DefaultDeviceID != before.DefaultDeviceID) ||
		(p.OpenWebEnabled && !before.OpenWebEnabled) || (p.CommandLineEnabled && !before.CommandLineEnabled) ||
		// On, it gives the Bot a screen and apps. Off, its commands run on the owner's computer again.
		p.OwnComputer != before.OwnComputer ||
		allowance(p.DailyMinutesLimit) > allowance(before.DailyMinutesLimit) || allowance(p.DailyUSDLimitCents) > allowance(before.DailyUSDLimitCents) {
		return true
	}
	if now, was := p.spaces(), before.spaces(); !was.Any && (now.Any || addsTo(now.These, was.These)) {
		return true
	}
	// A card without teams on it reaches every team.
	if namesTeams(before.AllowedProjects) && !namesTeams(p.AllowedProjects) {
		return true
	}
	if addsTo(p.AllowedProjects, before.AllowedProjects) || addsTo(p.AllowedNetworkHosts, before.AllowedNetworkHosts) ||
		addsTo(p.ApprovedActions, before.ApprovedActions) || addsTo(p.AllowedMcpServers, before.AllowedMcpServers) {
		return true
	}
	for _, site := range p.Sites {
		known := false
		for _, old := range before.Sites {
			known = known || (strings.EqualFold(old.Origin, site.Origin) && (old.ClickAllowed || !site.ClickAllowed))
		}
		if !known {
			return true
		}
	}
	return false
}

// allowance is how much a daily limit lets through. Zero stands for no limit.
func allowance(limit int) int {
	if limit <= 0 {
		return math.MaxInt
	}
	return limit
}

func addsTo(next, before []string) bool {
	return slices.ContainsFunc(next, func(item string) bool { return !slices.Contains(before, item) })
}

// namesTeams reports whether a card's list of folders and team ids keeps its Bot to certain teams.
func namesTeams(entries []string) bool {
	return slices.ContainsFunc(entries, func(id string) bool { return !strings.ContainsAny(id, `/\`) && !strings.HasPrefix(id, "ssh:") })
}

func hasNewUnknownPart(nextRaw, beforeRaw json.RawMessage) bool {
	var next, before map[string]any
	if len(bytes.TrimSpace(nextRaw)) > 0 && json.Unmarshal(nextRaw, &next) != nil {
		return true
	}
	if len(bytes.TrimSpace(beforeRaw)) > 0 && json.Unmarshal(beforeRaw, &before) != nil {
		return true
	}
	for part, value := range next {
		old, had := before[part]
		if !slices.Contains(knownCardParts, part) && (!had || !jsonEqual(value, old)) {
			return true
		}
	}
	return false
}

func jsonEqual(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}
