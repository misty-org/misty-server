package db

import (
	"errors"
	"github.com/google/uuid"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"sync"
	"testing"
	"time"
)

func TestLibraryCopySelectedVersionRechecksAudience(t *testing.T) {
	f := newArtifactsFixture(t, "selected")
	actor := f.crew.ID
	first := personalInput(newArtifactID(), 1, "private poster")
	if _, err := f.database.SavePersonalArtifact(f.ctx, actor, first); err != nil {
		t.Fatal(err)
	}
	input := LibraryCopy{Source: LibrarySource{ID: first.ID, Kind: "personal", Version: 1}, Destination: f.space.ID, Nonce: uuid.NewString()}
	if _, err := f.database.ReviewLibraryCopy(f.ctx, f.owner.ID, input); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatal(err)
	}
	rev, err := f.database.ReviewLibraryCopy(f.ctx, actor, input)
	if err != nil || rev.Name != "Poster.md" || rev.Destination.Audience != "Everyone in "+f.space.Name {
		t.Fatal(rev, err)
	}
	if _, err := f.database.CommitLibraryCopy(f.ctx, actor, input, NewArtifactObjectKey(), first.SHA256); !errors.Is(err, ErrLibraryConflict) {
		t.Fatal("no review", err)
	}
	input.Confirmation = rev.Confirmation
	if _, err := f.database.SavePersonalArtifact(f.ctx, actor, personalInput(first.ID, 2, "future")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var results [2]Artifact
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			saved, err := f.database.CommitLibraryCopy(f.ctx, actor, input, NewArtifactObjectKey(), first.SHA256)
			if err != nil {
				t.Errorf("copy %d %v", i, err)
			}
			results[i] = saved
		}(i)
	}
	wg.Wait()
	a := results[0]
	if a.ID == "" || a.ID != results[1].ID || a.ID == first.ID || a.BlobKey == first.ObjectKey || a.CurrentVersion != 1 || a.Path != "" || a.ThreadID != "" || a.AgentID != "" || a.SpaceID != f.space.ID {
		t.Fatal(results)
	}
	if _, err := f.database.Artifact(f.ctx, f.stranger.ID, f.space.ID, a.ID); err == nil {
		t.Fatal("outsider accessed copy")
	}
	changed := input
	changed.Source.Version = 2
	rev, err = f.database.ReviewLibraryCopy(f.ctx, actor, changed)
	if err != nil {
		t.Fatal(err)
	}
	changed.Confirmation = rev.Confirmation
	if _, err := f.database.CommitLibraryCopy(f.ctx, actor, changed, NewArtifactObjectKey(), rev.SHA256); !errors.Is(err, ErrLibraryConflict) {
		t.Fatal("nonce reused", err)
	}
	changed.Nonce = uuid.NewString()
	rev, err = f.database.ReviewLibraryCopy(f.ctx, actor, changed)
	if err != nil {
		t.Fatal(err)
	}
	changed.Confirmation = rev.Confirmation
	f.libEveryoneWithout(t, PermissionArtifactsWrite)
	if _, err := f.database.CommitLibraryCopy(f.ctx, actor, changed, NewArtifactObjectKey(), rev.SHA256); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatal("revoked", err)
	}
	keys, err := f.database.DeletePersonalArtifact(f.ctx, actor, first.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.RetireArtifactBlobs(f.ctx, keys); err != nil {
		t.Fatal(err)
	}
	if _, v, err := f.database.ArtifactContent(f.ctx, f.rest.ID, f.space.ID, a.ID, 1); err != nil || v.SHA256 != first.SHA256 {
		t.Fatal(v, err)
	}
}

func TestLibraryCopyManageRequiredToExportSpace(t *testing.T) {
	f := newArtifactsFixture(t, "export")
	a := f.create(t, f.crew.ID, "Poster.md", "space-only")
	in := LibraryCopy{Source: LibrarySource{Kind: "space", ID: a.ID, SpaceID: f.space.ID, Version: 1}, Destination: "personal", Nonce: uuid.NewString()}
	if _, err := f.database.ReviewLibraryCopy(f.ctx, f.crew.ID, in); !errors.Is(err, ErrLibraryForbidden) {
		t.Fatal(err)
	}
	r, err := f.database.ReviewLibraryCopy(f.ctx, f.owner.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Confirmation = r.Confirmation
	copy, err := f.database.CommitLibraryCopy(f.ctx, f.owner.ID, in, NewArtifactObjectKey(), a.SHA256)
	if err != nil || copy.SpaceID != "" || copy.BlobKey == a.BlobKey {
		t.Fatal(copy, err)
	}
}

func TestLibraryResultOnlyCopiesCompletedAssistantText(t *testing.T) {
	f := newAgentThreadFixture(t)
	thread := f.main.ID
	f.send(t, f.bob, thread, "ask", "i.bob", fakeAgentConnections{"i.bob": f.bob.ID})
	body := []byte(`{"v":2,"done":true,"message":{"role":"assistant","content":"Public response","state":"completed"},"items":[{"type":"tool","text":"private path"}]}`)
	m, _, err := f.database.PostAgentTurn(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, AgentTurn{Body: body, Done: true, Outcome: "done", TurnNonce: "test-turn", ConnectionID: "i.bob"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.ReleaseAgentLease(f.ctx, thread, "i.bob"); err != nil {
		t.Fatal(err)
	}
	in := LibraryCopy{Source: LibrarySource{Kind: "result", ID: thread, SpaceID: f.space.ID, ConversationID: f.channel.ID, Version: m.Seq}, Destination: f.space.ID, Nonce: uuid.NewString()}
	if _, err := f.database.ReviewLibraryCopy(f.ctx, f.alice.ID, in); err == nil {
		t.Fatal("other member exported response")
	}
	r, err := f.database.ReviewLibraryCopy(f.ctx, f.bob.ID, in)
	if err != nil || string(r.Response) != "Public response" {
		t.Fatalf("review %+v %v", r, err)
	}
	in.Confirmation = r.Confirmation
	a, err := f.database.CommitLibraryCopy(f.ctx, f.bob.ID, in, NewArtifactObjectKey(), r.SHA256)
	if err != nil || a.Name != "Response.md" || a.Path != "" || a.ThreadID != "" || a.Size != 15 {
		t.Fatal(a, err)
	}
}

func TestLibraryOutputAllowsOnlyTheChosenOutput(t *testing.T) {
	f := newAgentThreadFixture(t)
	thread := f.main.ID
	f.send(t, f.bob, thread, "ask", "i.bob", fakeAgentConnections{"i.bob": f.bob.ID})
	hash := artifactDigest("a")
	_, err := f.database.RecordAgentChunk(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, hash, "i.bob", NewAgentChunkObjectKey(), 1)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"files":[{"path":"outputs/graphic/Poster.md","size":1,"chunks":["` + hash + `"]},{"path":"private.txt","size":1,"chunks":["` + hash + `"]}]}`)
	_, err = f.database.PutAgentFolder(f.ctx, f.bob.ID, f.space.ID, f.channel.ID, thread, AgentFolderWrite{Version: 1, Body: body, Chunks: []string{hash}, TurnNonce: "turn-1", ConnectionID: "i.bob"})
	if err != nil {
		t.Fatal(err)
	}
	in := LibraryCopy{Source: LibrarySource{Kind: "output", ID: thread, SpaceID: f.space.ID, ConversationID: f.channel.ID, Version: 1, Path: "outputs/graphic/Poster.md"}, Destination: f.space.ID, Nonce: uuid.NewString()}
	r, err := f.database.ReviewLibraryCopy(f.ctx, f.bob.ID, in)
	if err != nil || r.Name != "Poster.md" || len(r.Chunks) != 1 || r.Chunks[0] != hash {
		t.Fatal(r, err)
	}
	for _, p := range []string{"private.txt", "outputs/../private.txt", "outputs/graphic/missing.md"} {
		in.Source.Path = p
		if _, err := f.database.ReviewLibraryCopy(f.ctx, f.bob.ID, in); err == nil {
			t.Fatal("exported", p)
		}
	}
}

func TestLibraryCopyLosingWriteAccessWhileWaitingForStorage(t *testing.T) {
	f := newArtifactsFixture(t, "copy-revoked")
	ctx, d, actor := f.ctx, f.database, f.crew.ID
	doc := personalInput(newArtifactID(), 1, "private")
	if _, err := d.SavePersonalArtifact(ctx, actor, doc); err != nil {
		t.Fatal(err)
	}
	in := LibraryCopy{Source: LibrarySource{ID: doc.ID, Kind: "personal", Version: 1}, Destination: f.space.ID, Nonce: uuid.NewString()}
	preview, err := d.ReviewLibraryCopy(ctx, actor, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Confirmation = preview.Confirmation
	blocker, err := d.Conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var pid int
	if _, err = blocker.Exec(`SELECT pg_advisory_xact_lock(hashtext($1))`, "storage-personal:"+actor); err != nil {
		t.Fatal(err)
	}
	if err = blocker.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := d.CommitLibraryCopy(ctx, actor, in, NewArtifactObjectKey(), doc.SHA256)
		result <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for count(t, d, `SELECT count(*) FROM pg_locks WHERE NOT granted AND $1=ANY(pg_blocking_pids(pid))`, pid) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("copy never entered storage wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	exec(t, d, `UPDATE space_roles SET permissions=array_remove(permissions,$2) WHERE space_id=$1 AND is_default`, f.space.ID, PermissionArtifactsWrite)
	if err = blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = <-result; !errors.Is(err, ErrLibraryForbidden) {
		t.Fatal("copy completed after write permission was revoked", err)
	}
	if count(t, d, `SELECT count(*) FROM library_copy_operations WHERE actor_id=$1 AND nonce=$2`, actor, in.Nonce) > 0 {
		t.Fatal("failed copy became durable")
	}
}
