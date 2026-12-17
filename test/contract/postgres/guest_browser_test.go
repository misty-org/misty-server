package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/db"
)

func TestBrowserGuestThread(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, user, space, channel, thread := f.ctx, f.database, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID
	expiry, limit := time.Now().Add(24*time.Hour), 1
	in := SpaceGuestLinkCreateInput{Scope: "comment", BrowserView: true, ExpiresAt: &expiry, MaxUses: &limit}
	create := func(id string) (*SpaceGuestLink, string, error) {
		return d.CreateSpaceGuestLink(ctx, id, space, channel, thread, in)
	}
	if err := d.SetSpaceGuestLinksEnabled(ctx, f.carol.ID, space, true); err == nil {
		t.Fatal("member enabled guest links")
	}
	if err := d.SetSpaceGuestLinksEnabled(ctx, user, space, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := create(user); !errors.Is(err, ErrGuestLinksDisabled) {
		t.Fatalf("disabled: %v", err)
	}
	if err := d.SetSpaceGuestLinksEnabled(ctx, user, space, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := create(f.carol.ID); err == nil {
		t.Fatal("unrelated member created a browser link")
	}
	link, token, err := create(user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ResolveGuestThreadLink(ctx, token, 5); !errors.Is(err, ErrGuestLinkNotFound) {
		t.Fatalf("raw read: %v", err)
	}
	if _, err := d.PostGuestThreadComment(ctx, token, "Visitor", "Hello"); !errors.Is(err, ErrGuestLinkNotFound) {
		t.Fatalf("raw post: %v", err)
	}
	if _, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "open", Token: token, Name: "test\u202E"}); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatal("invalid name", err)
	}
	type result struct {
		v   *GuestBrowserView
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			v, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "open", Token: token, Name: "Aster"})
			results <- result{v, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrGuestLinkExhausted) {
		t.Fatalf("concurrent redemption: %v / %v", first.err, second.err)
	}
	if first.v.Scope != "comment" || len(first.v.Session) != 43 || time.Until(first.v.ExpiresAt) > time.Hour+time.Second {
		t.Fatal("session scope or expiry")
	}
	links, err := d.ListSpaceGuestLinks(ctx, user, space, channel, thread, true)
	if err != nil || len(links) != 1 || links[0].UseCount != 1 {
		t.Fatalf("browser list: %v %d", err, len(links))
	}
	if links, err := d.ListSpaceGuestLinks(ctx, user, space, channel, thread, false); err != nil || len(links) != 0 {
		t.Fatalf("legacy list: %v %d", err, len(links))
	}
	comment := GuestBrowserRequest{Action: "comment", Session: first.v.Session, RequestID: "abcde123", Text: "@Scout <script>Never execute this</script>"}
	for range 2 {
		v, err := d.GuestBrowser(ctx, comment)
		if err != nil || v.Session != "" || len(v.Messages) != 1 || v.Messages[0].Text != comment.Text || v.Messages[0].Author != "Guest (Aster)" {
			t.Fatalf("comment or retry: %v", err)
		}
	}
	comment.Text = "altered"
	if _, err := d.GuestBrowser(ctx, comment); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatalf("changed retry: %v", err)
	}
	if count(t, d, "SELECT count(*) FROM space_agent_leases WHERE thread_id=$1", thread) != 0 {
		t.Fatal("guest acquired a lease")
	}
	if err := d.RevokeSpaceGuestLink(ctx, f.carol.ID, space, channel, thread, link.ID); err == nil {
		t.Fatal("unrelated user revoked link")
	}
	if err := d.RevokeSpaceGuestLink(ctx, user, space, channel, thread, link.ID); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"comment", "page", "check"} {
		comment.Action = action
		if _, err := d.GuestBrowser(ctx, comment); !errors.Is(err, ErrGuestLinkNotFound) {
			t.Fatalf("revoked %s: %v", action, err)
		}
	}
}

func TestBrowserGuestCommentFiles(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, user, space, channel, thread := f.ctx, f.database, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID
	if err := d.SetSpaceGuestLinksEnabled(ctx, user, space, true); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour)
	_, token, err := d.CreateSpaceGuestLink(ctx, user, space, channel, thread, SpaceGuestLinkCreateInput{Scope: "comment", BrowserView: true, ExpiresAt: &expiry})
	if err != nil {
		t.Fatal(err)
	}
	v, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "open", Token: token, Name: "Guest"})
	if err != nil {
		t.Fatal(err)
	}
	file := GuestCommentFile{Name: "notes.md", Text: "untrusted file contents"}
	comment := GuestBrowserRequest{Action: "comment", Session: v.Session, RequestID: "retry-123", Text: "Review notes", Files: []GuestCommentFile{file}}
	for range 2 {
		result, err := d.GuestBrowser(ctx, comment)
		if err != nil || len(result.Messages) != 1 || result.Messages[0].Text != comment.Text {
			t.Fatal("submission or replay", err)
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), file.Text) || strings.Contains(string(raw), file.Name) {
			t.Fatal("browser projection disclosed files")
		}
	}
	comment.Files[0].Text = "changed"
	if _, err := d.GuestBrowser(ctx, comment); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatal("changed retry", err)
	}
	comment.RequestID = "escaped-body"
	comment.Files[0].Text = strings.Repeat("<", 16000)
	if _, err := d.GuestBrowser(ctx, comment); !errors.Is(err, ErrSpaceInvalid) {
		t.Fatal("escaped request too large", err)
	}
	rows, err := d.AgentThreadMessages(ctx, user, space, channel, thread, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Kind != "comment" {
		t.Fatal("member history", err)
	}
	var body struct {
		Files []GuestCommentFile `json:"guest_files"`
	}
	if json.Unmarshal(rows[0].Body, &body) != nil || len(body.Files) != 1 || body.Files[0] != file {
		t.Fatal("attachment not preserved for members")
	}
	_, legacy, err := d.CreateSpaceGuestLink(ctx, user, space, channel, thread, SpaceGuestLinkCreateInput{Scope: "read"})
	if err != nil {
		t.Fatal(err)
	}
	view, err := d.ResolveGuestThreadLink(ctx, legacy, 10)
	if err != nil || len(view.Messages) != 1 {
		t.Fatal("legacy read", err)
	}
	projected := string(view.Messages[0].Body)
	if strings.Contains(projected, file.Name) || strings.Contains(projected, file.Text) || !strings.Contains(projected, comment.Text) {
		t.Fatal("legacy projection disclosed files or lost comment")
	}
	if count(t, d, "SELECT count(*) FROM space_agent_leases WHERE thread_id=$1", thread) != 0 {
		t.Fatal("file triggered an agent")
	}
}

func TestBrowserGuestPagingAndDisable(t *testing.T) {
	f := newAgentThreadFixture(t)
	ctx, d, user, space, channel, thread := f.ctx, f.database, f.alice.ID, f.space.ID, f.channel.ID, f.main.ID
	if err := d.SetSpaceGuestLinksEnabled(ctx, user, space, true); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(10 * time.Minute)
	_, token, err := d.CreateSpaceGuestLink(ctx, user, space, channel, thread, SpaceGuestLinkCreateInput{BrowserView: true, ExpiresAt: &expiry})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 41 {
		s := fmt.Sprintf("message-%d", i)
		if _, err := d.PostAgentThreadComment(ctx, user, space, channel, thread, s, s); err != nil {
			t.Fatal(err)
		}
	}
	open := GuestBrowserRequest{Action: "open", Token: token, Name: "Reader"}
	v, err := d.GuestBrowser(ctx, open)
	if err != nil || v.ExpiresAt.After(expiry.Add(time.Millisecond)) || v.Before == 0 || len(v.Messages) != 40 || v.Messages[0].Text != "message-1" {
		t.Fatalf("page: %v", err)
	}
	older, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "page", Session: v.Session, Before: v.Before})
	if err != nil || older.Before != 0 || len(older.Messages) != 1 || older.Messages[0].Text != "message-0" {
		t.Fatalf("earlier: %v", err)
	}
	if _, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "comment", Session: v.Session, RequestID: "abcd-123", Text: "ignored"}); !errors.Is(err, ErrGuestLinkReadOnly) {
		t.Fatal("read only", err)
	}
	if _, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "comment", Session: v.Session, RequestID: "abcd-123", Text: "ignored", Files: []GuestCommentFile{{Name: "notes.txt", Text: "ignored"}}}); !errors.Is(err, ErrGuestLinkReadOnly) {
		t.Fatal("read only with file", err)
	}
	if _, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "leave", Session: v.Session}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "page", Session: v.Session}); !errors.Is(err, ErrGuestLinkNotFound) {
		t.Fatal("ended session", err)
	}
	v, err = d.GuestBrowser(ctx, open)
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		if err := d.SetSpaceGuestLinksEnabled(ctx, user, space, enabled); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GuestBrowser(ctx, GuestBrowserRequest{Action: "check", Session: v.Session}); !errors.Is(err, ErrGuestLinkNotFound) {
			t.Fatal("session revived", err)
		}
		if _, err := d.GuestBrowser(ctx, open); !errors.Is(err, ErrGuestLinkNotFound) {
			t.Fatal("link revived", err)
		}
	}
}
