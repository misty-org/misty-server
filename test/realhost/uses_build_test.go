package realhost

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// untried says why no group uses a tool for real. Each is still called, to see that it refuses what it has to.
var untried = map[string]string{}

// standsIn puts a small program of the test's own in front of one that would reach outside this test, such as the
// owner's simulators. It writes down what it was told.
func (s *scene) standsIn(name, answer string) {
	s.Helper()
	s.write(filepath.Join(s.dir, "agents", name), "#!/bin/sh\nprintf '%s\\n' \""+name+" $*\" >> '"+filepath.Join(s.dir, "told.log")+"'\n"+answer+"\n", 0o700)
}

func toldTo(words string) check {
	return func(s *scene, _ called) string {
		raw, _ := os.ReadFile(filepath.Join(s.dir, "told.log"))
		if !strings.Contains(string(raw), s.fill(words)) {
			return "the programs were told " + tail(string(raw), 500)
		}
		return ""
	}
}

const (
	settles  = `{"scripts":{"settle":"echo settled > settled.txt"}}`
	theProof = `SELECT kind||' '||label||' '||state||' '||coalesce(exit_code,'') FROM build_proof_checks WHERE conversation='{chat}' ORDER BY started_at DESC, rowid DESC LIMIT 1`
	aPicture = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
)

var forge = []use{
	{tool: "forge_issue_list", args: args{"projectId": "{project}"}, lands: []check{says("The tap drips"), forgeGot("issue list")}},
	{tool: "forge_issue_get", args: args{"projectId": "{project}", "number": 7}, lands: []check{says("The tap drips", "Drip"), forgeGot("issue view 7")}},
	{tool: "forge_issue_create", args: args{"projectId": "{project}", "title": "Paint it", "body": "White"}, asks: true, lands: []check{forgeGot("issue create --title Paint it --body White")}},
	{tool: "forge_issue_comment", args: args{"projectId": "{project}", "number": 7, "body": "Fixed soon"}, asks: true, lands: []check{forgeGot("issue comment 7 --body Fixed soon")}},
	{tool: "forge_pr_list", args: args{"projectId": "{project}"}, lands: []check{says("The tap drips"), forgeGot("pr list")}},
	{tool: "forge_pr_get", args: args{"projectId": "{project}", "number": 7}, lands: []check{says("The tap drips"), forgeGot("pr view 7")}},
}

var buildGroups = []group{{
	name:    "files in a project",
	pages:   []string{"my_work"},
	project: true,
	ready: func(s *scene) {
		s.write(filepath.Join(s.project.folder, ".misty.zip.txt"), "x", 0o600)
	},
	uses: []use{
		{tool: "projects_list", lands: []check{says("site")}},
		{tool: "projects_search", args: args{"projectId": "{project}", "query": "kitchen"}, lands: []check{says("README.md")}},
		{tool: "files_places", lands: []check{says("{project}")}},
		{tool: "files_list", args: args{"path": "."}, lands: []check{says("README.md", "check.sh")}},
		{tool: "files_read", args: args{"path": "README.md"}, lands: []check{says("It has a kitchen page.")}},
		{tool: "files_info", args: args{"path": "check.sh"}, lands: []check{says("check.sh")}},
		{tool: "files_stat", args: args{"path": "check.sh"}, lands: []check{says(`"size":33`)}},
		{tool: "files_create_folder", args: args{"path": "docs"}, asks: true, lands: []check{there("docs")}},
		{tool: "files_write", args: args{"path": "docs/plan.txt", "content": "one sink\ntwo taps\n"}, asks: true, lands: []check{fileHas("docs/plan.txt", "one sink\ntwo taps\n")}},
		{tool: "files_edit", args: args{"path": "docs/plan.txt", "oldText": "two", "newText": "three"}, asks: true, lands: []check{fileHas("docs/plan.txt", "one sink\nthree taps\n")}},
		{tool: "files_edit", args: args{"path": "docs/plan.txt", "oldText": "nine", "newText": "ten"}, asks: true, no: "plan.txt", lands: []check{fileHas("docs/plan.txt", "one sink\nthree taps\n")}},
		{tool: "files_glob", args: args{"path": ".", "pattern": "**/*.txt"}, lands: []check{says("plan.txt")}},
		{tool: "files_grep", args: args{"path": ".", "pattern": "three t[a-z]+"}, lands: []check{says("plan.txt", "three taps")}},
		{tool: "files_search", args: args{"folder": ".", "query": "plan"}, lands: []check{says("plan.txt")}},
		{tool: "files_search_content", args: args{"folder": ".", "query": "three taps"}, lands: []check{says("plan.txt")}},
		{tool: "files_rename", args: args{"path": "docs/plan.txt", "name": "list.txt"}, asks: true, lands: []check{there("docs/list.txt"), gone("docs/plan.txt")}},
		{tool: "files_copy", args: args{"paths": []string{"docs/list.txt"}, "to": "."}, asks: true, lands: []check{fileHas("list.txt", "one sink\nthree taps\n"), there("docs/list.txt")}},
		{tool: "files_move", args: args{"from": "list.txt", "to": "docs/second.txt"}, asks: true, lands: []check{there("docs/second.txt"), gone("list.txt")}},
		{tool: "files_zip", args: args{"paths": []string{"docs"}, "to": "docs.zip"}, asks: true, lands: []check{there("docs.zip"), func(s *scene, _ called) string {
			out, _ := exec.Command("unzip", "-l", s.at("docs.zip")).CombinedOutput()
			if !strings.Contains(string(out), "docs/list.txt") {
				return "the archive holds " + string(out)
			}
			return ""
		}}},
		{tool: "files_extract", args: args{"path": "docs.zip", "to": "again"}, asks: true, lands: []check{fileHas("again/docs/list.txt", "one sink\nthree taps\n")}},
		// Full access would ask as well, but this test works in a temporary folder, where anything may be deleted.
		{tool: "files_delete", args: args{"path": "again"}, asks: true, lands: []check{gone("again")}},
		// The person's Trash is theirs, so this test puts nothing in it.
		{tool: "files_trash", args: args{"path": "no-such-file.txt"}, asks: true, no: "no-such-file"},
		{tool: "files_read", args: args{"path": "{home}/host.log"}, no: "*"},
		{tool: "files_write", args: args{"path": "../../escape.txt", "content": "no"}, asks: true, no: "*", lands: []check{gone("../../escape.txt")}},
	},
	then: func(s *scene) {
		if head := s.git(s.project.folder, "log", "--oneline"); strings.Count(head, "\n") != 0 {
			s.Errorf("the agent committed: %s", head)
		}
	},
}, {
	name:    "git in a chat",
	pages:   []string{"my_work"},
	project: true,
	ready: func(s *scene) {
		folder := s.project.folder
		s.git(folder, "checkout", "-q", "-b", "misty/sink")
		s.write(filepath.Join(folder, "README.md"), "# Site\n\nIt has a kitchen page with a sink.\n", 0o600)
		s.write(filepath.Join(folder, "misty.json"), settles, 0o600)
		s.git(folder, "add", "-A")
		s.git(folder, "commit", "-q", "-m", "Add a sink")
		sum := sha256.Sum256([]byte(settles))
		trusted := args{folder: args{"file": "misty.json", "sha256": hex.EncodeToString(sum[:]), "trustedAtMs": 1}}
		s.write(filepath.Join(s.dir, ".misty", "dev", "default", "script_trust.json"), str(trusted), 0o600)
	},
	uses: append([]use{
		{tool: "forge_branch_push", args: args{"projectId": "{project}", "branch": "misty/sink"}, asks: true, lands: []check{gitSays("with a sink", "remote:", "show", "misty/sink:README.md")}},
		{tool: "forge_branch_push", args: args{"projectId": "{project}", "branch": "main"}, asks: true, lands: []check{says("main")}},
		{tool: "forge_pr_create_draft", args: args{"projectId": "{project}", "branch": "misty/sink", "title": "Add a sink", "body": "It has one now"}, asks: true, lands: []check{forgeGot("pr create"), forgeGot("--draft"), forgeGot("Add a sink")}},
		{tool: "forge_pr_create", args: args{"projectId": "{project}", "title": "A sink for real", "body": "Ready"}, asks: true, lands: []check{forgeGot("pr create --title A sink for real --body Ready")}},
		{tool: "forge_pr_review", args: args{"projectId": "{project}", "number": 7, "event": "comment", "body": "Looks good"}, asks: true, lands: []check{forgeGot("pr review 7 --comment --body Looks good")}},
		{tool: "forge_pr_merge", args: args{"projectId": "{project}", "number": 7, "method": "squash"}, asks: true, lands: []check{forgeGot("pr merge 7 --squash")}},
		{tool: "worktree_create", args: args{"projectId": "{project}", "branch": "misty/try"}, always: true, lands: []check{there(".worktrees/misty-try/README.md"), gitSays("misty/try", "branch", "--list", "misty/try"), gitSays("", "status", "--porcelain", "--", ".worktrees")}},
		{tool: "worktree_list", args: args{"projectId": "{project}"}, lands: []check{says("misty-try")}},
		{tool: "worktree_status", args: args{"path": ".worktrees/misty-try"}, lands: []check{says("misty/try")}},
		// The repository's own script runs only after the person has seen it, and from then on at once.
		{tool: "files_write", args: args{"path": ".worktrees/misty-try/misty.json", "content": `{"scripts":{"settle":"touch unseen.txt"}}`}, asks: true, lands: []check{there(".worktrees/misty-try/misty.json")}},
		{tool: "worktree_settle", args: args{"projectId": "{project}", "path": ".worktrees/misty-try"}, asks: true, no: "trusted", lands: []check{gone(".worktrees/misty-try/unseen.txt")}},
		{tool: "files_write", args: args{"path": ".worktrees/misty-try/misty.json", "content": settles}, asks: true, lands: []check{fileHas(".worktrees/misty-try/misty.json", settles)}},
		{tool: "worktree_settle", args: args{"projectId": "{project}", "path": ".worktrees/misty-try"}, asks: true, lands: []check{fileHas(".worktrees/misty-try/settled.txt", "settled\n")}},
		{tool: "worktree_remove", args: args{"path": ".worktrees/misty-try", "force": true}, asks: true, lands: []check{gone(".worktrees/misty-try")}},
	}, forge...),
}, {
	name:    "a project as a bot",
	alone:   true,
	bot:     true,
	pages:   []string{"my_work"},
	project: true,
	ready: func(s *scene) {
		s.write(filepath.Join(s.dir, "private.txt"), "the owner's own", 0o600)
		s.ids["head"] = s.git(s.project.folder, "rev-parse", "HEAD")
	},
	uses: append([]use{
		{tool: "projects_list", lands: []check{says("site")}},
		{tool: "projects_search", args: args{"projectId": "{project}", "query": "kitchen"}, lands: []check{says("README.md")}},
		{tool: "files_write", args: args{"path": "plan.txt", "content": "one\n"}, no: "command_clone_prepare"},
		{tool: "command_clone_prepare", args: args{"projectId": "{project}"}, lands: []check{keeps("folder", "clone_dir"), there("README.md", ".git")}},
		{tool: "files_places", lands: []check{says("{folder}")}},
		{tool: "files_write", args: args{"path": "plan.txt", "content": "one\ntwo\n"}, lands: []check{fileHas("plan.txt", "one\ntwo\n")}},
		{tool: "files_edit", args: args{"path": "plan.txt", "oldText": "two", "newText": "three"}, lands: []check{fileHas("plan.txt", "one\nthree\n")}},
		{tool: "files_read", args: args{"path": "plan.txt"}, lands: []check{says("three")}},
		{tool: "files_move", args: args{"from": "plan.txt", "to": "kept.txt"}, lands: []check{there("kept.txt"), gone("plan.txt")}},
		{tool: "files_list", args: args{"path": "."}, lands: []check{says("kept.txt")}},
		{tool: "files_trash", args: args{"path": "kept.txt"}, lands: []check{gone("kept.txt"), keeps("trashed", "trash_path"), there("{trashed}")}},
		{tool: "files_read", args: args{"path": "{home}/private.txt"}, no: "*"},
		{tool: "command_run", args: args{"argv": []string{"/bin/sh", "-c", "echo hi > note.txt; cat note.txt"}}, lands: []check{says("hi"), fileHas("note.txt", "hi\n")}},
		{tool: "command_run", args: args{"argv": []string{"/bin/sh", "-c", "cat {home}/private.txt; echo no > {home}/outside.txt; rm note.txt"}}, lands: []check{silent("the owner's own"), gone("{home}/outside.txt")}},
		{tool: "files_write", args: args{"path": "README.md", "content": "# Site\n\nIt has a kitchen page with a sink.\n"}, lands: []check{fileHas("README.md", "# Site\n\nIt has a kitchen page with a sink.\n")}},
		{tool: "command_diff", lands: []check{says("with a sink")}},
		{tool: "command_test", args: args{"argv": []string{"./check.sh"}}, lands: []check{says(`"exit_code":0`, `"passed":true`)}},
		{tool: "command_install", args: args{"argv": []string{"./npm", "install"}}, lands: []check{says("installed install")}},
		{tool: "forge_branch_push", args: args{"projectId": "{project}", "branch": "misty/sink"}, asks: true, lands: []check{gitSays("with a sink", "remote:", "show", "misty/sink:README.md")}},
		{tool: "forge_pr_create_draft", args: args{"projectId": "{project}", "branch": "misty/sink", "title": "Add a sink", "body": "It has one now"}, asks: true, lands: []check{forgeGot("pr create"), forgeGot("--draft")}},
		{tool: "forge_pr_merge", args: args{"projectId": "{project}", "number": 7}, asks: true, lands: []check{forgeGot("pr merge 7")}},
		{tool: "worktree_create", args: args{"projectId": "{project}", "branch": "misty/try"}, lands: []check{there(".worktrees/misty-try/README.md")}},
		{tool: "worktree_list", args: args{"projectId": "{project}"}, lands: []check{says("misty/try")}},
		{tool: "worktree_status", args: args{"path": ".worktrees/misty-try"}, lands: []check{says("misty/try")}},
		{tool: "worktree_remove", args: args{"path": ".worktrees/misty-try"}, lands: []check{gone(".worktrees/misty-try")}},
	}, forge...),
	then: func(s *scene) {
		p := s.project
		if p.git(p.folder, "rev-parse", "HEAD") != s.ids["head"] || p.git(p.folder, "status", "--porcelain") != "" {
			s.Error("the Bot changed its owner's own copy")
		}
		if p.git(p.remote, "rev-parse", "main") != s.ids["head"] {
			s.Error("the main branch of the remote moved")
		}
	},
}, {
	name:    "proof",
	project: true,
	ready: func(s *scene) {
		out, err := exec.Command("sh", "-c", "echo "+aPicture+" | base64 -d > '"+filepath.Join(s.project.folder, "sink.png")+"'").CombinedOutput()
		if err != nil {
			s.Fatalf("%v %s", err, out)
		}
	},
	uses: []use{
		{tool: "proof_run", args: args{"argv": []string{"./check.sh"}, "checkKind": "test", "label": "A sink"}, asks: true, lands: []check{onMac("test A sink failed 1", theProof)}},
		{tool: "files_write", args: args{"path": "README.md", "content": "# Site\n\nIt has a sink.\n"}, asks: true, lands: []check{there("README.md")}},
		{tool: "proof_run", args: args{"argv": []string{"./check.sh"}, "checkKind": "test", "label": "A sink", "cwd": "{project}"}, asks: true, lands: []check{onMac("test A sink passed 0", theProof), keeps("check", "proofId")}},
		{tool: "proof_add", args: args{"label": "The sink", "path": "sink.png"}, lands: []check{onMac("The sink image/png", `SELECT label||' '||media FROM build_proof_pictures WHERE conversation='{chat}'`)}},
		{tool: "proof_checklist", args: args{"items": []any{args{"label": "There is a sink"}}}, lands: []check{onMac("There is a sink 0", `SELECT label||' '||done FROM build_proof_items WHERE conversation='{chat}'`), func(s *scene, _ called) string {
			s.ids["item"] = s.local(`SELECT id FROM build_proof_items WHERE conversation='{chat}'`)
			return ""
		}}},
		{tool: "proof_checklist", args: args{"items": []any{args{"id": "{item}", "done": true, "proofIds": []string{"{check}"}}}}, lands: []check{
			onMac(`1 ["{check}"] 0`, `SELECT done||' '||proof_ids||' '||(reviewed_at IS NOT NULL) FROM build_proof_items WHERE conversation='{chat}'`)}},
		{tool: "proof_read", lands: []check{says("There is a sink", "A sink", "{check}", "The sink")}},
	},
}, {
	name:    "waiting",
	project: true,
	ready: func(s *scene) {
		s.ids["finish"] = filepath.Join(s.dir, "finish")
		other := s.ownChatIn(s.project)
		s.ids["other"] = other.id
		finish := make(chan struct{})
		s.Cleanup(func() {
			select {
			case <-finish:
			default:
				close(finish)
			}
		})
		s.brain.when("Dig a hole", func(turn *turn) string { turn.works(finish); return "The hole is dug." })
		s.brain.when("[WAKE EVENTS", func(turn *turn) string {
			if strings.Contains(turn.Prompt, "Look at the kettle") {
				close(finish)
			}
			return "Seen."
		})
		other.begin("Dig a hole")
		s.until("the other chat works", func() bool { return s.brain.got("Dig a hole") == 1 })
	},
	uses: []use{
		{tool: "wake_at", args: args{"inMinutes": 600, "note": "Water the plants"}, lands: []check{keeps("later", "wakeId"), onMac("time Water the plants open", `SELECT kind||' '||note||' '||state FROM build_chat_waits WHERE id='{later}'`)}},
		{tool: "wake_list", lands: []check{says("{later}", "Water the plants")}},
		{tool: "wake_cancel", args: args{"wakeId": "{later}"}, lands: []check{onMac("0", `SELECT count(*) FROM build_chat_waits WHERE id='{later}' AND state='open'`)}},
		{tool: "wake_command", args: args{"argv": []string{"/bin/sh", "-c", "sleep 1; echo the kettle boils > kettle.txt; cat kettle.txt"}, "note": "Look at the kettle"}, asks: true, lands: []check{
			keeps("kettle", "wakeId"), soon(fileHas("kettle.txt", "the kettle boils\n"))}},
		{tool: "wake_chat", args: args{"sessionId": "{other}", "note": "Look at the hole"}, lands: []check{keeps("hole", "wakeId"), onMac("chat {other}", `SELECT kind||' '||other FROM build_chat_waits WHERE id='{hole}'`)}},
	},
	then: func(s *scene) {
		for _, note := range []string{"Look at the kettle", "Look at the hole"} {
			s.until("the chat goes on for: "+note, func() bool {
				for _, turn := range s.brain.heard() {
					if strings.Contains(turn.Prompt, "[WAKE EVENTS") && strings.Contains(turn.Prompt, note) {
						return note != "Look at the kettle" || strings.Contains(turn.Prompt, "the kettle boils")
					}
				}
				return false
			})
		}
		if s.brain.got("Water the plants") != 0 {
			s.Error("the chat still waits for what it canceled")
		}
	},
}, {
	name:    "helpers",
	pages:   []string{"my_work"},
	project: true,
	ready: func(s *scene) {
		s.ids["sleeper"] = ""
		s.brain.when("Count to three", func(*turn) string { return "One, two, three." })
		s.brain.when("Now to four", func(*turn) string { return "One, two, three, four." })
		never := make(chan struct{})
		s.brain.when("Sleep for a year", func(turn *turn) string { turn.works(never); return "Awake." })
		other := s.ownChatIn(s.project)
		s.ids["other"] = other.id
		s.brain.when("Guard the door", func(turn *turn) string { turn.works(never); return "Guarded." })
		s.brain.when("Who is there", func(*turn) string { return "It is the plumber." })
		other.say("Hello")
	},
	uses: []use{
		{tool: "agents_list", lands: []check{says("claude")}},
		{tool: "agents_start", args: args{"tasks": []any{args{"agent": "claude", "task": "Count to three", "title": "Counter", "projectId": "{project}"}}}, asks: true, lands: []check{keeps("counter", "agents", "id")}},
		{tool: "agents_wait", lands: []check{says("One, two, three.", `"all_finished":true`)}},
		{tool: "agents_message", args: args{"to": "{counter}", "body": "Now to four"}, asks: true, lands: []check{says(`"sent":true`)}},
		{tool: "agents_wait", lands: []check{says("three, four.")}},
		{tool: "agents_start", args: args{"tasks": []any{args{"agent": "claude", "task": "Sleep for a year", "title": "Sleeper", "projectId": "{project}"}}}, asks: true, lands: []check{keeps("sleeper", "agents", "id"), soon(func(s *scene, _ called) string {
			if s.brain.got("Sleep for a year") == 0 {
				return "the agent hasn't begun"
			}
			return ""
		})}},
		{tool: "agents_stop", args: args{"taskId": "{sleeper}"}, asks: true, lands: []check{says(`"stopped":true`, `"state":"stopped"`), soon(func(s *scene, _ called) string {
			if now := s.app.ticket(s.ids["sleeper"]); now.State != "stopped" {
				return "the agent is " + now.State
			}
			return ""
		})}},
		{tool: "agents_send_message", args: args{"targetConversationId": "{other}", "body": "Who is there?", "waitForReply": true, "timeoutSecs": 30}, asks: true, lands: []check{says("It is the plumber."), func(s *scene, _ called) string {
			for _, now := range s.app.turns(s.ids["other"]) {
				if now.StartedBy == "message" && now.State == "done" {
					return ""
				}
			}
			return "the other chat has no such message"
		}}},
	},
}, {
	name:  "simulators and ports",
	pages: []string{"my_work"},
	ready: func(s *scene) {
		s.ids["folder"] = s.chat.folder
		s.ids["phone"] = "0A1B2C3D-0000-4000-8000-000000000001"
		s.standsIn("xcrun", `case "$2" in
list) echo '{"devices":{"iOS":[{"name":"Test phone","udid":"`+s.ids["phone"]+`","state":"Shutdown"}]}}' ;;
io) echo picture > "$5" ;;
esac`)
		s.standsIn("idb", "")
		s.standsIn("adb", "echo emulator-5554 device")
		s.standsIn("ssh", "exec sleep 60")
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			s.Fatal(err)
		}
		_ = free.Close()
	},
	uses: []use{
		{tool: "device_list", lands: []check{says("Test phone", "emulator-5554")}},
		{tool: "device_boot", args: args{"udid": "{phone}"}, asks: true, lands: []check{toldTo("xcrun simctl boot {phone}")}},
		{tool: "device_open_url", args: args{"udid": "{phone}", "url": "http://localhost:3000"}, asks: true, lands: []check{toldTo("xcrun simctl openurl {phone} http://localhost:3000")}},
		{tool: "device_screenshot", args: args{"udid": "{phone}", "path": "outputs/home.png"}, lands: []check{fileHas("outputs/home.png", "picture\n")}},
		{tool: "device_screenshot", args: args{"udid": "{phone}", "path": "outputs/home.png"}, no: "new .png"},
		{tool: "device_tap", args: args{"udid": "{phone}", "x": 10, "y": 20}, asks: true, lands: []check{toldTo("idb ui tap --udid {phone} 10 20")}},
		{tool: "device_tap", args: args{"udid": "emulator-5554", "x": 11, "y": 21}, asks: true, lands: []check{toldTo("adb -s emulator-5554 shell input tap 11 21")}},
		{tool: "device_swipe", args: args{"udid": "{phone}", "x1": 1, "y1": 2, "x2": 3, "y2": 4}, asks: true, lands: []check{toldTo("idb ui swipe --udid {phone} 1 2 3 4")}},
		{tool: "device_type_text", args: args{"udid": "{phone}", "text": "hello there"}, asks: true, lands: []check{toldTo("idb ui text --udid {phone} hello there")}},
		{tool: "device_type_text", args: args{"udid": "emulator-5554", "text": "it's; rm -rf /"}, asks: true, lands: []check{toldTo(`'it'\''s;%srm%s-rf%s/'`)}},
		{tool: "device_rotate", args: args{"udid": "emulator-5554", "orientation": "landscape"}, asks: true, lands: []check{toldTo("adb -s emulator-5554 shell settings put system user_rotation 1")}},
		{tool: "device_rotate", args: args{"udid": "{phone}", "orientation": "landscape"}, asks: true, no: "not supported for iOS"},
		{tool: "ports_forward", args: args{"host": "dev@build.example.com", "remotePort": 3000, "label": "The shop"}, asks: true, keep: "port", lands: []check{soon(toldTo(":127.0.0.1:3000 -- dev@build.example.com"))}},
		{tool: "ports_list", lands: []check{says("{port}", "The shop", `"active":true`)}},
		{tool: "ports_close", args: args{"id": "{port}"}, asks: true, lands: []check{says("{port}")}},
		{tool: "ports_list", lands: []check{silent("{port}")}},
		{tool: "ports_forward", args: args{"host": "-oProxyCommand=touch x", "remotePort": 3000}, asks: true, no: "valid SSH host"},
		// A secret goes only where its owner said. None here has such a place, so this looks at no secret at all.
		{tool: "secrets_http", args: args{"secretName": "SHOP_KEY", "url": "https://shop.example.com/prices"}, no: "no explicit allowed_domains"},
	},
}}

// With Full access nobody is asked about ordinary steps, but a worktree waits for its person as long as Hub › Git says so.
func TestAWorktreeWaitsForAYes(t *testing.T) {
	w := newWorld(t)
	w.openAll(w.space)
	project := w.newProject("site")
	w.openMisty(project)
	c := w.ownChatIn(project)
	c.cli.full = full
	at := func(name string) string { return filepath.Join(project.folder, ".worktrees", name) }
	w.brain.when("Make two worktrees", func(turn *turn) string {
		for _, name := range []string{"one", "two"} {
			t.Logf("%s", turn.shell("misty worktree create '"+project.folder+"' "+name+" 2>&1").Result)
		}
		return "Done"
	})
	sent := c.begin("Make two worktrees")
	first := w.asks("worktree")
	if _, err := os.Stat(at("one")); err == nil {
		t.Error("the worktree was there before the answer")
	}
	w.decide(w.mac, first, "refused")
	w.until("it asks again", func() bool { return len(w.questions("pending")) == 1 })
	w.decide(w.mac, w.asks("worktree"), "allowed_once")
	if how := c.ends(sent); how != "done" {
		t.Errorf("the turn is %s", how)
	}
	if _, err := os.Stat(at("one")); err == nil {
		t.Error("the worktree that was refused is there")
	}
	if _, err := os.Stat(at("two")); err != nil {
		t.Error("the worktree that was allowed isn't there")
	}
}
