package db

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestRepositoryURLsAcceptOnlyRemotesGitReachesWithoutASecret(t *testing.T) {
	for _, valid := range []string{
		"https://github.com/misty-org/misty",
		"https://github.com/misty-org/misty.git",
		"https://git.example.com:8443/team/app.git/",
		"ssh://git@github.com/misty-org/misty.git",
		"ssh://git@gitlab.example.com:2222/group/sub/app",
		"git@github.com:misty-org/misty.git",
		"gitserver:team/app",
		"  https://github.com/misty-org/misty  ",
	} {
		if _, err := NormalizeRepositoryURL(valid); err != nil {
			t.Errorf("NormalizeRepositoryURL(%q) = %v, want it accepted", valid, err)
		}
	}
	for _, invalid := range []string{
		"",
		"https://ana:token@github.com/misty-org/misty",
		"https://ana@github.com/misty-org/misty",
		"ssh://git:secret@github.com/misty-org/misty",
		"http://github.com/misty-org/misty",
		"file:///Users/ana/repo",
		"/Users/ana/repo",
		"../repo",
		"ext::sh -c touch% /tmp/pwned",
		"fd::17",
		"-uploadpack=touch /tmp/x",
		"git@github.com:-oProxyCommand=touch",
		"https://github.com/-misty",
		"https://github.com/misty org/misty",
		"https://github.com/misty\norg",
		"https://github.com/misty-org/misty?ref=main",
		"https://github.com/misty-org/misty#main",
		"https://github.com/",
		"https://-github.com/misty-org/misty",
		"C:repo",
		`C:\Users\ana\repo`,
		"git@github.com:",
		"https://github.com/misty-org%2Fmisty",
		"https://[::1]/team/app",
		"https://github.com:port/team/app",
		"https://" + strings.Repeat("a", 2048) + ".com/x",
	} {
		if _, err := NormalizeRepositoryURL(invalid); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("NormalizeRepositoryURL(%q) = %v, want ErrSpaceInvalid", invalid, err)
		}
	}
}

func TestOneRepositoryHasOneKeyWhicheverWayItIsWritten(t *testing.T) {
	want := "github.com/misty-org/misty"
	for _, written := range []string{
		"https://github.com/misty-org/misty",
		"https://GitHub.com/misty-org/misty.git",
		"https://github.com/misty-org/misty/",
		"https://github.com:443/misty-org/misty.git/",
		"ssh://git@github.com/misty-org/misty.git",
		"ssh://git@github.com:22/misty-org/misty",
		"git@github.com:misty-org/misty.git",
		"git@github.com:/misty-org/misty",
		"github.com:misty-org/misty.git",
	} {
		if got := RepositoryRemoteKey(written); got != want {
			t.Errorf("RepositoryRemoteKey(%q) = %q, want %q", written, got, want)
		}
	}
	if got := RepositoryRemoteKey("https://github.com/Misty-Org/Misty"); got != "github.com/Misty-Org/Misty" {
		t.Errorf("the path keeps its case: %q", got)
	}
	if got := RepositoryRemoteKey("file:///tmp/repo"); got != "" {
		t.Errorf("a refused remote has the key %q", got)
	}
}

func TestRepositoryBranchesAreNamesGitTakes(t *testing.T) {
	for _, valid := range []string{"", "main", "release/2026.12", "feature/ana-login"} {
		if _, err := NormalizeRepositoryBranch(valid); err != nil {
			t.Errorf("NormalizeRepositoryBranch(%q) = %v", valid, err)
		}
	}
	for _, invalid := range []string{"-main", "a b", "a..b", "main.lock", "a~1", "a^", "a:b", "/main", "main/", ".hidden",
		"feature/.x", "a//b", "@", "a@{1}", "main.", strings.Repeat("b", 256)} {
		if _, err := NormalizeRepositoryBranch(invalid); !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("NormalizeRepositoryBranch(%q) = %v, want ErrSpaceInvalid", invalid, err)
		}
	}
	if _, err := NormalizeChannelRepository(ChannelRepository{DefaultBranch: "main"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Errorf("a branch with no repository = %v", err)
	}
	cleared, err := NormalizeChannelRepository(ChannelRepository{})
	if err != nil || cleared != (ChannelRepository{}) {
		t.Errorf("no repository = %+v, %v", cleared, err)
	}
}

func TestAManifestCarriesABaseExactlyWhenItsChannelHasARepository(t *testing.T) {
	repository := sql.NullString{String: "git@github.com:misty-org/misty.git", Valid: true}
	plain := sql.NullString{}
	commit := strings.Repeat("a1", 20)
	cases := []struct {
		name       string
		repository sql.NullString
		body       string
		fine       bool
	}{
		{"a plain folder", plain, `{"files":[]}`, true},
		{"a plain folder naming a base", plain, `{"files":[],"base":{"commit":"` + commit + `"}}`, false},
		{"a repository folder with no base", repository, `{"files":[]}`, false},
		{"a repository folder", repository, `{"files":[],"base":{"commit":"` + commit + `","branch":"main","remote_key":"github.com/misty-org/misty"}}`, true},
		{"a SHA-256 base", repository, `{"files":[],"base":{"commit":"` + strings.Repeat("0f", 32) + `"}}`, true},
		{"a short base", repository, `{"files":[],"base":{"commit":"abc123"}}`, false},
		{"an uppercase base", repository, `{"files":[],"base":{"commit":"` + strings.ToUpper(commit) + `"}}`, false},
		{"another repository's base", repository, `{"files":[],"base":{"commit":"` + commit + `","remote_key":"github.com/other/repo"}}`, false},
		{"a base on a branch Git refuses", repository, `{"files":[],"base":{"commit":"` + commit + `","branch":"-x"}}`, false},
		{"not an object", repository, `[]`, false},
	}
	for _, c := range cases {
		err := checkedManifestBase(c.repository, []byte(c.body))
		if c.fine && err != nil {
			t.Errorf("%s = %v, want it taken", c.name, err)
		}
		if !c.fine && !errors.Is(err, ErrSpaceInvalid) {
			t.Errorf("%s = %v, want ErrSpaceInvalid", c.name, err)
		}
	}
}
