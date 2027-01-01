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
