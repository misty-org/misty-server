package realhost

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
)

func (p *project) filesChapter(c *chapter) {
	c.reads("my_work")
	c.does("files_places", nil)
	c.refused("files_write", map[string]any{"path": "plan.txt", "content": "one\n"}, "command_clone_prepare")
	c.does("command_clone_prepare", map[string]any{"projectId": p.folder})
	c.does("files_write", map[string]any{"path": "plan.txt", "content": "one\ntwo\n"})
	c.does("files_edit", map[string]any{"path": "plan.txt", "oldText": "two", "newText": "three"})
	c.has(c.does("files_read", map[string]any{"path": "plan.txt"}), "three")
	c.does("files_move", map[string]any{"from": "plan.txt", "to": "kept.txt"})
	c.has(c.does("files_list", map[string]any{"path": "."}), "kept.txt")
	c.does("files_trash", map[string]any{"path": "kept.txt"})
	c.refused("files_read", map[string]any{"path": "kept.txt"}, "")
	c.write(filepath.Join(c.dir, "private.txt"), "the owner's own", 0o600)
	c.refused("files_read", map[string]any{"path": filepath.Join(c.dir, "private.txt")}, "")
	c.refused("files_write", map[string]any{"path": "../../escape.txt", "content": "no"}, "")
	run := func(line string) called {
		return c.does("command_run", map[string]any{"argv": []string{"/bin/sh", "-c", line}})
	}
	c.has(run("echo hi > note.txt; cat note.txt"), "hi")
	outside := filepath.Join(c.dir, "outside.txt")
	c.turn.tool("command_run", map[string]any{"argv": []string{"/bin/sh", "-c", "echo no > " + outside}})
	if _, err := os.Stat(outside); err == nil {
		c.Errorf("a command wrote outside the job's folder")
	}
	c.has(run("cat "+filepath.Join(c.dir, "private.txt")+" 2>&1; true"), "not permitted")
}

// project is a folder of the owner with a Git repository, its remote and a stand-in for GitHub's program.
type project struct {
	*world
	name, folder, remote, asked, workspace string
}

func (w *world) git(folder string, args ...string) string {
	w.Helper()
	command := exec.Command("git", append([]string{"-C", folder}, args...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Owner", "GIT_COMMITTER_NAME=Owner",
		"GIT_AUTHOR_EMAIL=owner@example.com", "GIT_COMMITTER_EMAIL=owner@example.com")
	out, err := command.CombinedOutput()
	if err != nil {
		w.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newProject makes the project and opens it in Misty on the computer, as its owner does.
func (w *world) newProject(name string) *project {
	w.Helper()
	p := &project{world: w, name: name, folder: filepath.Join(w.dir, "work", name), remote: filepath.Join(w.dir, "remotes", name+".git"),
		asked: filepath.Join(w.dir, "gh.log"), workspace: "ws_" + uuid.NewString()}
	for _, dir := range []string{p.folder, p.remote} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			w.Fatal(err)
		}
	}
	w.git(p.remote, "init", "-q", "--bare", "-b", "main")
	w.git(p.folder, "init", "-q", "-b", "main")
	w.write(filepath.Join(p.folder, "README.md"), "# Site\n\nIt has a kitchen page.\n", 0o600)
	w.write(filepath.Join(p.folder, "check.sh"), "#!/bin/sh\ngrep -q sink README.md\n", 0o700)
	w.write(filepath.Join(p.folder, "npm"), "#!/bin/sh\necho \"installed $1\"\n", 0o700)
	w.git(p.folder, "add", "-A")
	w.git(p.folder, "commit", "-q", "-m", "Start")
	w.git(p.folder, "remote", "add", "origin", p.remote)
	w.git(p.folder, "push", "-q", "origin", "main")
	w.write(filepath.Join(w.dir, "agents", "gh"), `#!/bin/sh
printf '%s\n' "$*" >> '`+p.asked+`'
case "$1 $2" in
"issue list"|"pr list") echo '[{"number":7,"title":"The tap drips","state":"OPEN"}]' ;;
"issue view"|"pr view") echo '{"number":7,"title":"The tap drips","state":"OPEN","body":"Drip"}' ;;
"issue create") echo 'https://github.com/example/site/issues/8' ;;
"pr create") echo 'https://github.com/example/site/pull/9' ;;
"issue comment") echo 'https://github.com/example/site/issues/7#issuecomment-1' ;;
*) echo '{}' ;;
esac
`, 0o700)
	// The app says each time which folders are open, all of them.
	w.linked[p.workspace] = p.folder
	w.app.must(map[string]any{"ProjectFoldersLinked": map[string]any{"folders": slices.Sorted(maps.Values(w.linked)), "ssh": []string{},
		"workspaces": w.linked}})
	return p
}

func (p *project) chapter(c *chapter) {
	c.reads("my_work")
	before := p.git(p.folder, "rev-parse", "HEAD")
	c.has(c.does("projects_list", nil), p.name)
	c.has(c.does("projects_search", map[string]any{"projectId": p.folder, "query": "kitchen"}), "README.md")
	c.does("command_clone_prepare", map[string]any{"projectId": p.folder})
	c.does("files_write", map[string]any{"path": "README.md", "content": "# Site\n\nIt has a kitchen page with a sink.\n"})
	c.has(c.does("command_diff", nil), "with a sink")
	c.does("command_test", map[string]any{"argv": []string{"./check.sh"}})
	c.does("command_install", map[string]any{"argv": []string{"./npm", "install"}})
	c.does("forge_branch_push", map[string]any{"projectId": p.folder, "branch": "misty/sink"})
	if text := p.git(p.remote, "show", "misty/sink:README.md"); !strings.Contains(text, "with a sink") {
		c.Errorf("the pushed branch doesn't have the change: %s", text)
	}
	c.does("forge_pr_create_draft", map[string]any{"projectId": p.folder, "branch": "misty/sink", "title": "Add a sink", "body": "It has one now"})
	c.has(c.does("forge_pr_list", map[string]any{"projectId": p.folder}), "The tap drips")
	c.has(c.does("forge_pr_get", map[string]any{"projectId": p.folder, "number": 7}), "The tap drips")
	c.has(c.does("forge_issue_list", map[string]any{"projectId": p.folder}), "The tap drips")
	c.has(c.does("forge_issue_get", map[string]any{"projectId": p.folder, "number": 7}), "The tap drips")
	c.does("forge_issue_create", map[string]any{"projectId": p.folder, "title": "Paint it", "body": "White"})
	c.does("forge_issue_comment", map[string]any{"projectId": p.folder, "number": 7, "body": "Fixed soon"})
	c.does("worktree_create", map[string]any{"projectId": p.folder, "branch": "misty/try"})
	listed := c.does("worktree_list", map[string]any{"projectId": p.folder})
	c.has(listed, "misty/try")
	c.does("worktree_status", map[string]any{"path": ".worktrees/misty-try"})
	c.does("worktree_remove", map[string]any{"path": ".worktrees/misty-try"})
	// A Bot works in its own copy.
	if now := p.git(p.folder, "rev-parse", "HEAD"); now != before || p.git(p.folder, "status", "--porcelain") != "" {
		c.Errorf("the Bot changed its owner's own copy")
	}
	if head := p.git(p.remote, "rev-parse", "main"); head != before {
		c.Errorf("the main branch of the remote moved")
	}
}

func (p *project) botsChapter(c *chapter) {
	c.reads("bots", "my_work", "hub")
	c.has(c.does("bots_list", nil), "Scout")
	other := c.one(`SELECT id FROM owner_bots WHERE owner_user_id=$1 AND name='Scout'`, c.person.ID)
	c.has(c.does("bots_get", map[string]any{"botId": other}), "Scout")
	c.does("bots_ask", map[string]any{"toBotId": other, "question": "What is the answer?"})
	c.does("bots_delegate", map[string]any{"toBotId": other, "prompt": "Look for taps"})
	c.does("bots_job_history", map[string]any{"botId": c.bot.id})
	c.does("bots_conversation_title", map[string]any{"title": "House work"})
	c.has(c.does("bots_checklist", map[string]any{"items": []any{map[string]any{"label": "The walls are painted"}}}), "The walls are painted")
	c.has(c.does("bots_checklist", map[string]any{"items": []any{map[string]any{"id": "c1", "done": true, "facts": []any{"f1_000000"}}}}), "not a fact of this job")
	c.does("bots_checklist", map[string]any{"items": []any{map[string]any{"id": "c1", "skip": "There is nothing to paint with"}}})
	c.does("bots_propose", map[string]any{"name": "Painter", "job": "Paint", "why": "There is a lot to paint"})
	c.does("bots_update_self", map[string]any{"manner": "Short answers"})
	schedule := c.does("automations_save", map[string]any{"botId": c.bot.id, "deviceId": c.mac.id, "name": "Morning", "cronExpr": "0 9 1 1 *", "prompt": "Morning look"}).id()
	of := map[string]any{"automationId": schedule}
	c.has(c.does("automations_get", of), "Morning")
	c.has(c.does("automations_list", nil), "Morning")
	c.does("automations_set_enabled", map[string]any{"automationId": schedule, "enabled": false})
	c.does("automations_set_enabled", map[string]any{"automationId": schedule, "enabled": true})
	c.does("automations_run_now", of)
	c.does("automations_history", of)
	c.does("automations_trash", of)
	c.does("automations_restore", of)
	c.has(c.does("computers_list", nil), c.mac.id)
	c.does("workspaces_list", nil)
	agents := c.does("agents_list", nil)
	c.has(agents, "claude")
	c.does("agents_start", map[string]any{"tasks": []any{map[string]any{"agent": "claude", "task": "Count to three", "title": "Counter", "projectId": "site"}}})
	c.has(c.does("agents_wait", nil), "42")
	session := c.one(`SELECT id FROM owner_agent_sessions WHERE owner_user_id=$1 AND workspace_id=$2`, c.person.ID, p.workspace)
	if session == "" {
		c.Errorf("the started agent has no chat in Work")
	}
	c.until("the started agent's chat ends", func() bool {
		return c.one(`SELECT status FROM owner_agent_sessions WHERE id=$1`, session) == "idle"
	})
	c.has(c.does("chats_list", nil), session)
	c.has(c.does("chats_read", map[string]any{"sessionId": session}), "Count to three", "42")
}
