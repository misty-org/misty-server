package db

import (
	"errors"
	. "github.com/misty-org/misty-server/internal/platform/db"
	"testing"
)

func TestArchiveRespectsReadersAndRetainsThreadPlacement(t *testing.T) {
	f := newAgentThreadFixture(t)
	d := f.database
	on, off := true, false
	person, space, channel, id := f.alice.ID, f.space.ID, f.channel.ID, f.main.ID
	group := "Release"
	if _, err := d.SetAgentThreadPinned(f.ctx, person, space, channel, id, true, nil); err != nil {
		t.Fatal(err)
	}
	before, err := d.SetAgentThreadLifecycle(f.ctx, person, space, channel, id, AgentThreadLifecyclePatch{Settled: &on, GroupName: &group})
	if err != nil || before.SettledAt == nil {
		t.Fatalf("settling: %+v %v", before, err)
	}
	archive := func(user, thread string, value bool) (AgentThreadLifecycle, error) {
		return d.SetAgentThreadLifecycle(f.ctx, user, space, channel, thread, AgentThreadLifecyclePatch{Archived: &value})
	}
	first, err := archive(person, id, true)
	if err != nil || first.ArchivedAt == nil || !first.SettledAt.Equal(*before.SettledAt) || first.GroupName == nil || *first.GroupName != group {
		t.Fatalf("archiving lost placement: %+v %v", first, err)
	}
	again, err := archive(person, id, true)
	if err != nil || again.ArchivedAt == nil || !again.ArchivedAt.Equal(*first.ArchivedAt) {
		t.Fatalf("retry: %+v %v", again, err)
	}
	other, err := d.SpaceAgentThreadsByArchive(f.ctx, f.bob.ID, space, "", 0, &on)
	if err != nil || len(other.Threads) != 0 {
		t.Fatalf("archive leaked to another member: %+v %v", other, err)
	}
	active, err := d.SpaceAgentThreadsByArchive(f.ctx, person, space, "", 0, &off)
	if err != nil || indexed(active, id) != nil {
		t.Fatalf("archived pin leaked to active page: %+v %v", active, err)
	}
	full, err := d.SpaceAgentThreads(f.ctx, person, space, "", 0)
	if err != nil || indexed(full, id) == nil || indexed(full, id).ArchivedAt == nil {
		t.Fatalf("full index no longer available: %+v %v", full, err)
	}
	stranger := f.outsider(t)
	if _, err := archive(stranger.ID, id, false); err == nil {
		t.Fatal("outsider restored a thread")
	}
	if _, err := d.SpaceAgentThreadsByArchive(f.ctx, stranger.ID, space, "", 0, &on); err == nil {
		t.Fatal("outsider listed an archive")
	}
	if _, err := d.SetAgentThreadLifecycle(f.ctx, person, space, channel, id, AgentThreadLifecyclePatch{Archived: &off, Settled: &off}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("mixed updates accepted: %v", err)
	}
	second, err := d.CreateAgentThread(f.ctx, person, space, channel, AgentThreadInput{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive(person, second.ID, true); err != nil {
		t.Fatal(err)
	}
	page, err := d.SpaceAgentThreadsByArchive(f.ctx, person, space, "", 1, &on)
	if err != nil || !page.ArchiveSupported || len(page.Threads) != 1 || page.Next == "" {
		t.Fatalf("archive page one: %+v %v", page, err)
	}
	next, err := d.SpaceAgentThreadsByArchive(f.ctx, person, space, page.Next, 1, &on)
	if err != nil || len(next.Threads) != 1 || next.Next != "" || next.Threads[0].ID == page.Threads[0].ID {
		t.Fatalf("archive page two: %+v %v", next, err)
	}
	restored, err := archive(person, id, false)
	if err != nil || restored.ArchivedAt != nil || !restored.SettledAt.Equal(*before.SettledAt) {
		t.Fatalf("restore: %+v %v", restored, err)
	}
	active, err = d.SpaceAgentThreadsByArchive(f.ctx, person, space, "", 0, &off)
	row := indexed(active, id)
	if err != nil || row == nil || row.PinnedAt == nil || row.ArchivedAt != nil || row.GroupName == nil || *row.GroupName != group {
		t.Fatalf("lost metadata: %+v %v", row, err)
	}
}

func TestArchiveLeavesRunningAndQueuedTurnsAlone(t *testing.T) {
	f := newAgentThreadFixture(t)
	conns := fakeAgentConnections{"i.bob": f.bob.ID}
	f.send(t, f.bob, f.main.ID, "bob-1", "i.bob", conns)
	f.send(t, f.bob, f.main.ID, "bob-2", "i.bob", conns)
	on := true
	if _, err := f.database.SetAgentThreadLifecycle(f.ctx, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID, AgentThreadLifecyclePatch{Archived: &on}); !errors.Is(err, ErrAgentThreadBusy) {
		t.Fatalf("archive while running: %v", err)
	}
	active, err := f.database.SpaceAgentThreads(f.ctx, f.alice.ID, f.space.ID, "", 0)
	row := indexed(active, f.main.ID)
	if err != nil || row == nil || row.LeaseUserID == nil || row.Queued != 1 || row.ArchivedAt != nil {
		t.Fatalf("working thread changed: %+v %v", row, err)
	}
}
