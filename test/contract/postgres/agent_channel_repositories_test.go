package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func baseManifest(commit, remoteKey string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"files": []any{}, "base": map[string]string{"commit": commit, "branch": "main", "remote_key": remoteKey}})
	return raw
}

func TestAnAgentChannelNamesItsRepositoryAndItsThreadsStartFromACommitOnIt(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.bob": f.bob.ID}
	repository := ChannelRepository{URL: "git@github.com:misty-org/misty.git", DefaultBranch: "main"}

	if _, err := f.database.SetSpaceChannelRepository(f.ctx, f.carol.ID, f.space.ID, f.channel.ID, repository); !errors.Is(err, ErrSpaceForbidden) {
		t.Fatalf("a member who can't manage the channel set its repository: %v", err)
	}
	for _, bad := range []ChannelRepository{
		{URL: "https://ana:token@github.com/misty-org/misty"},
		{URL: "ext::sh -c id"},
		{URL: "https://github.com/misty-org/misty", DefaultBranch: "-main"},
	} {
		if _, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, bad); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("the repository %+v = %v", bad, err)
		}
	}
	named, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, repository)
	if err != nil || named.RepositoryURL == nil || *named.RepositoryURL != repository.URL ||
		named.RepositoryDefaultBranch == nil || *named.RepositoryDefaultBranch != "main" || named.RepositoryKey != "github.com/misty-org/misty" {
		t.Fatalf("naming the repository = %+v, %v", named, err)
	}
	listed, err := f.database.SpaceConversations(f.ctx, f.carol.ID, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range listed {
		if item.ID == f.channel.ID {
			found = item.RepositoryURL != nil && *item.RepositoryURL == repository.URL && item.RepositoryKey == "github.com/misty-org/misty"
		}
		if item.Kind != ChannelKindAgent && item.RepositoryURL != nil {
			t.Fatalf("a %s channel carries a repository: %+v", item.Kind, item)
		}
	}
	if !found {
		t.Fatalf("the channel list doesn't carry the repository: %+v", listed)
	}

	thread := f.main.ID
	f.send(t, f.bob, thread, "bob-1", "i.bob", conns)
	commit := strings.Repeat("a1", 20)
	write := AgentFolderWrite{Version: 1, Expected: 0, Chunks: []string{}, TurnNonce: "turn-1", ConnectionID: "i.bob"}
	for name, body := range map[string]json.RawMessage{
		"no base":                   json.RawMessage(`{"files":[]}`),
		"a short commit":            baseManifest("abc123", "github.com/misty-org/misty"),
		"another repository's base": baseManifest(commit, "github.com/someone/else"),
	} {
		attempt := write
		attempt.Body = body
		if _, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, attempt); !errors.Is(err, ErrSpaceInvalid) {
			t.Fatalf("a repository thread's manifest with %s = %v", name, err)
		}
	}
	write.Body = baseManifest(commit, "github.com/misty-org/misty")
	if version, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, write); err != nil || version != 1 {
		t.Fatalf("a manifest starting from a commit = %d, %v", version, err)
	}

	moved := ChannelRepository{URL: "https://github.com/misty-org/other"}
	if _, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, moved); !errors.Is(err, ErrChannelRepositoryInUse) {
		t.Fatalf("moving a channel whose threads work in its repository = %v", err)
	}
	if _, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, ChannelRepository{}); !errors.Is(err, ErrChannelRepositoryInUse) {
		t.Fatalf("clearing a channel whose threads work in its repository = %v", err)
	}
	branch := repository
	branch.DefaultBranch = "release"
	if changed, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, branch); err != nil ||
		changed.RepositoryDefaultBranch == nil || *changed.RepositoryDefaultBranch != "release" {
		t.Fatalf("changing only the default branch = %+v, %v", changed, err)
	}
	if kept := text(t, f.database, `SELECT repository_url FROM space_conversations WHERE id=$1`, f.channel.ID); kept != repository.URL {
		t.Fatalf("the repository is kept as %q", kept)
	}
}

func TestARepositoryIsNamedWhenAnAgentChannelIsMadeAndNeverOnOtherKinds(t *testing.T) {
	f := newAgentThreadFixture(t)
	repository := ChannelRepository{URL: "https://github.com/misty-org/misty"}
	multi, _, err := f.database.CreateSpaceChannel(f.ctx, f.alice.ID, f.space.ID, NewSpaceChannel{
		Title: "builder", Kind: ChannelKindAgent, AgentID: bobAgentID, Repository: repository})
	if err != nil || multi.RepositoryURL == nil || *multi.RepositoryURL != repository.URL || multi.RepositoryDefaultBranch != nil {
		t.Fatalf("a Multi agent channel made with a repository = %+v, %v", multi, err)
	}
	single, _, err := f.database.CreateSpaceChannel(f.ctx, f.bob.ID, f.space.ID, NewSpaceChannel{
		Title: "mine", Audience: ChannelAudienceSingle, AgentID: bobAgentID,
		Repository: ChannelRepository{URL: "git@github.com:bob/notes.git", DefaultBranch: "trunk"}})
	if err != nil || single.RepositoryKey != "github.com/bob/notes" || single.RepositoryDefaultBranch == nil || *single.RepositoryDefaultBranch != "trunk" {
		t.Fatalf("a Single agent channel made with a repository = %+v, %v", single, err)
	}
	if _, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, single.ID, ChannelRepository{}); err == nil {
		t.Fatal("someone else changed a Single channel's repository")
	}
	cleared, err := f.database.SetSpaceChannelRepository(f.ctx, f.bob.ID, f.space.ID, single.ID, ChannelRepository{})
	if err != nil || cleared.RepositoryURL != nil || cleared.RepositoryKey != "" {
		t.Fatalf("its maker clearing a Single channel's repository = %+v, %v", cleared, err)
	}
	if _, _, err := f.database.CreateSpaceChannel(f.ctx, f.alice.ID, f.space.ID, NewSpaceChannel{
		Title: "general", Kind: ChannelKindText, Repository: repository}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a text channel with a repository = %v", err)
	}
	if _, _, err := f.database.CreateSpaceChannel(f.ctx, f.alice.ID, f.space.ID, NewSpaceChannel{
		Title: "bob", Audience: ChannelAudienceDirect, PeerUserID: f.bob.ID, Repository: repository}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a Direct chat with a repository = %v", err)
	}
	plainChannel, _, err := f.database.CreateSpaceChannel(f.ctx, f.alice.ID, f.space.ID, NewSpaceChannel{Title: "plain", Kind: ChannelKindText})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.SetSpaceChannelRepository(f.ctx, f.alice.ID, f.space.ID, plainChannel.ID, repository); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("naming a repository on a text channel = %v", err)
	}

	conns := fakeAgentConnections{"i.bob": f.bob.ID}
	f.send(t, f.bob, f.main.ID, "bob-1", "i.bob", conns)
	plain := AgentFolderWrite{Version: 1, Expected: 0, Chunks: []string{}, TurnNonce: "turn-1", ConnectionID: "i.bob",
		Body: baseManifest(strings.Repeat("b2", 20), "")}
	if _, err := f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, f.main.ID, plain); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("a plain channel's manifest naming a base = %v", err)
	}
}
