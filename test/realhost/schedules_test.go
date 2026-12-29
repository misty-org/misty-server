package realhost

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// schedule makes an automation for a Bot. A script is signed by its owner, on the phone.
func (w *world) schedule(b *bot, cron, prompt, script string, tools ...string) string {
	w.Helper()
	made := map[string]any{"bot_id": b.id, "device_id": w.mac.id, "name": "Rounds", "cron_expr": cron, "timezone": "UTC",
		"instructions": prompt, "time_limit_seconds": 120}
	if script != "" {
		raw, err := json.Marshal(append([]string{}, tools...))
		if err != nil {
			w.Fatal(err)
		}
		sum, _, err := db.ComputeAutomationScriptSHA256(script, raw)
		if err != nil {
			w.Fatal(err)
		}
		made["script_text"], made["script_tools_json"], made["approved_device_id"] = script, json.RawMessage(raw), w.phone.id
		made["script_approval_sig"] = w.phone.sign(w.T, security.DomainAutomationScript, db.CanonicalAutomationScriptPayload(sum), 1)
	}
	var saved struct {
		ID string `json:"id"`
	}
	w.ask(w.phone, http.MethodPost, "/me/automations", made, &saved)
	return saved.ID
}

// schedulesRun is how each run of a schedule went: "woke_bot" when it found something new, "quiet" when it didn't.
func (w *world) schedulesRun(id string) string {
	return w.one(`SELECT COALESCE(string_agg(state,',' ORDER BY started_at),'') FROM owner_bot_automation_runs WHERE automation_id=$1`, id)
}

// Schedules run by themselves, as a prompt or as a signed script, once for each time, and also when asked for by hand.
func TestSchedules(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	team := w.team()
	b := w.newBot("Ada", nil)
	w.brain.when("Do the rounds", func(turn *turn) string {
		turn.reads(w.space, "tasks")
		if said := turn.tool("teams_task_create", map[string]any{"spaceId": w.space, "teamId": team, "title": "From a schedule"}); !said.OK {
			t.Errorf("a scheduled job's tool: %s", said)
		}
		return "Done the rounds"
	})
	yearly := "0 9 1 1 *"
	byHand := w.schedule(b, yearly, "Do the rounds", "")
	w.ask(w.phone, http.MethodPost, "/me/automations/"+byHand+"/run-now", map[string]any{}, nil)
	asked := time.Now()
	w.until("Run now runs", func() bool { return w.tasks("From a schedule") == 1 && w.schedulesRun(byHand) == "woke_bot" })
	if took := time.Since(asked); took > 15*time.Second {
		t.Errorf("Run now took %s", took)
	}

	everyMinute := w.schedule(b, "* * * * *", "Do the rounds", "")
	w.until("its time comes", func() bool { return w.tasks("From a schedule") >= 2 })
	w.ask(w.phone, http.MethodPost, "/me/automations/"+everyMinute+"/enabled", map[string]any{"enabled": false}, nil)

	// A script reads what its Bot may read and wakes the Bot with what it found. It changes nothing others see.
	finished := func(id string) string {
		w.until("the script ends", func() bool {
			return w.count(`SELECT count(*) FROM owner_bot_automation_runs WHERE automation_id=$1 AND finished_at IS NOT NULL`, id) == 1
		})
		return w.schedulesRun(id) + " " + w.one(`SELECT error_text||stdout_excerpt FROM owner_bot_automation_runs WHERE automation_id=$1`, id)
	}
	reads := w.schedule(b, yearly, "", "set -e\nmisty permissions.read '{\"page\":\"tasks\",\"spaceId\":\""+w.space+"\"}' >/dev/null\nmisty teams.list '{\"spaceId\":\""+w.space+"\"}'\necho counted\n", "teams.list")
	writes := w.schedule(b, yearly, "", "set -e\nmisty teams.task_create '{\"spaceId\":\""+w.space+"\",\"teamId\":\""+team+"\",\"title\":\"From a script\"}'\n",
		"teams.task_create")
	for _, id := range []string{reads, writes} {
		w.ask(w.phone, http.MethodPost, "/me/automations/"+id+"/run-now", map[string]any{}, nil)
	}
	if how := finished(reads); !strings.HasPrefix(how, "woke_bot") || !strings.Contains(how, "counted") || !strings.Contains(how, team) {
		t.Fatalf("a script that reads: %s", how)
	}
	if how := finished(writes); !strings.HasPrefix(how, "failed") || w.tasks("From a script") != 0 {
		t.Fatalf("a script that writes for others: %s", how)
	}
	w.until("the Bot hears what the script found", func() bool { return w.brain.got("counted") > 0 })

	// After Stop all Bots its schedules wait too, and go on once its owner signed for the Bot, without a word to it.
	w.until("the Bot is done", func() bool {
		return w.count(`SELECT count(*) FROM owner_runs WHERE owner_user_id=$1 AND state='running'`, w.person.ID) == 0
	})
	w.ask(w.phone, http.MethodPost, "/me/bots/stop-all", map[string]any{}, nil)
	w.app.must("StopAllBots")
	runNow := "/me/automations/" + byHand + "/run-now"
	if status, text := w.send(w.phone, http.MethodPost, runNow, map[string]any{}); status != http.StatusForbidden || !strings.Contains(string(text), "bot_requires_reconfirm") {
		t.Fatalf("a stopped Bot's schedule: %d %s", status, text)
	}
	w.saveBot(b, nil)
	w.ask(w.phone, http.MethodPost, runNow, map[string]any{}, nil)
	// It says the same as last time, so nothing is new.
	w.until("it goes on", func() bool { return w.schedulesRun(byHand) == "woke_bot,quiet" })
	w.door.allow(`^PATCH /v1/me/runs/\S+ 409 .*run_stopped`)
}

// A script runs in a program of its own that is locked in: it can't open the owner's files, and one that never ends
// is stopped with its Bots.
func TestAScriptIsLockedInAndEnds(t *testing.T) {
	w := newWorld(t)
	b := w.newBot("Ada", nil)
	secret := filepath.Join(w.dir, "secret.txt")
	if err := os.WriteFile(secret, []byte("only mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	yearly := "0 9 1 1 *"
	runs := func(script string) string {
		id := w.schedule(b, yearly, "", script)
		w.ask(w.phone, http.MethodPost, "/me/automations/"+id+"/run-now", map[string]any{}, nil)
		return id
	}
	said := func(id string) string {
		return w.schedulesRun(id) + " " + w.one(`SELECT error_text||stdout_excerpt FROM owner_bot_automation_runs WHERE automation_id=$1`, id)
	}
	peeks := runs("read -r line < '" + secret + "' && echo \"$line\"\necho changed > '" + secret + "'\necho tried\n")
	w.until("the script that peeks ends", func() bool { return strings.Contains(said(peeks), "tried") })
	if how := said(peeks); strings.Contains(how, "only mine") {
		t.Errorf("a script read the owner's file: %s", how)
	}
	if now, _ := os.ReadFile(secret); string(now) != "only mine" {
		t.Errorf("a script changed the owner's file to %q", now)
	}

	endless := runs("while :; do :; done")
	scripts := func() int {
		out, _ := exec.Command("pgrep", "-f", "misty-agents script").Output()
		return len(strings.Fields(string(out)))
	}
	w.until("the endless one runs", func() bool { return w.schedulesRun(endless) == "running" && scripts() > 0 })
	w.app.must("StopAllBots")
	w.until("it is gone", func() bool { return scripts() == 0 })
	w.until("its run has an end", func() bool { return w.schedulesRun(endless) != "running" })
	w.door.allow(` 40[39] `)
}
