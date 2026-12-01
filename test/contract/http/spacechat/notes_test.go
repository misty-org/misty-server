package spacechat

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type note struct {
	ID             string         `json:"id"`
	SpaceID        string         `json:"space_id"`
	Title          string         `json:"title"`
	Markdown       string         `json:"markdown"`
	LifecycleState string         `json:"lifecycle_state"`
	Visibility     string         `json:"visibility"`
	ContentReceipt map[string]any `json:"content_receipt"`
}

func newNote(p *apitest.Person, space string, body map[string]any) note {
	var out note
	p.Do(http.MethodPost, "/v1/spaces/"+space+"/notes", body).Want(http.StatusCreated).Decode(&out)
	return out
}

func notesOf(p *apitest.Person, path string) []note {
	var out struct {
		Notes []note `json:"notes"`
	}
	p.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&out)
	return out.Notes
}

func hasNote(list []note, id string) bool {
	for _, item := range list {
		if item.ID == id {
			return true
		}
	}
	return false
}

func TestANoteIsWrittenReadAppendedAndDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	created := newNote(ana, space, map[string]any{"title": "Tides", "markdown": "High at noon."})
	digest := sha256.Sum256([]byte("High at noon."))
	if created.ContentReceipt["markdown_sha256"] != hex.EncodeToString(digest[:]) || created.ContentReceipt["operation"] != "create" {
		t.Fatalf("receipt %v", created.ContentReceipt)
	}
	path := "/v1/spaces/" + space + "/notes/" + created.ID
	var read note
	ben.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&read)
	if read.Title != "Tides" || !strings.Contains(read.Markdown, "High at noon.") {
		t.Fatalf("read back %+v", read)
	}
	var appended note
	ana.Do(http.MethodPut, path+"/content", map[string]string{"append": "Low at six."}).Want(http.StatusOK).Decode(&appended)
	if !strings.Contains(appended.Markdown, "High at noon.") || !strings.Contains(appended.Markdown, "Low at six.") {
		t.Fatalf("append gave %q", appended.Markdown)
	}
	var replaced note
	ana.Do(http.MethodPut, path+"/content", map[string]string{"title": "Tide table", "markdown": "Fresh."}).Want(http.StatusOK).Decode(&replaced)
	if replaced.Title != "Tide table" || strings.Contains(replaced.Markdown, "noon") {
		t.Fatalf("replace gave %+v", replaced)
	}
	ana.Do(http.MethodPut, path+"/content", map[string]string{"title": "Only the title"}).Want(http.StatusOK)
	if !hasNote(notesOf(ben, "/v1/spaces/"+space+"/notes"), created.ID) {
		t.Fatal("the note is not listed")
	}
	if !hasNote(notesOf(ben, "/v1/spaces/"+space+"/notes?q=Fresh"), created.ID) {
		t.Fatal("search does not find the note")
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/notes?q=", nil).Want(http.StatusBadRequest)
	var backlinks struct {
		Backlinks []any `json:"backlinks"`
	}
	ben.Do(http.MethodGet, path+"/backlinks", nil).Want(http.StatusOK).Decode(&backlinks)
	if backlinks.Backlinks == nil {
		t.Fatal("backlinks is not a list")
	}
	ana.Do(http.MethodDelete, path, nil).Want(http.StatusNoContent)
	refused(t, ben.Do(http.MethodGet, path, nil))
	if hasNote(notesOf(ana, "/v1/spaces/"+space+"/notes"), created.ID) {
		t.Fatal("a deleted note is still listed")
	}
}

func TestANoteStartsEmptyAndAppendingFillsIt(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	created := newNote(ana, space, map[string]any{"title": "Log"})
	var appended note
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/notes/"+created.ID+"/content", map[string]string{"append": "Day one."}).
		Want(http.StatusOK).Decode(&appended)
	if strings.TrimSpace(appended.Markdown) != "Day one." {
		t.Fatalf("append to empty gave %q", appended.Markdown)
	}
}

func TestNoteContentIsValidated(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	created := newNote(ana, space, map[string]any{"title": "Log"})
	path := "/v1/spaces/" + space + "/notes/" + created.ID
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes", map[string]any{"title": "Big", "markdown": strings.Repeat("m", 100_001)}).
		Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes", map[string]any{"title": "Odd", "surprise": true}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path+"/content", map[string]string{"markdown": "a", "append": "b"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path+"/content", map[string]string{"append": strings.Repeat("a", 100_001)}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path+"/content", strings.Repeat("x", 600<<10)).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, path, map[string]any{}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, path, nil).Want(http.StatusMethodNotAllowed)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/notes", nil).Want(http.StatusMethodNotAllowed)
	refused(t, ana.Do(http.MethodPut, "/v1/spaces/"+space+"/notes/note_missing/content", map[string]string{"markdown": "x"}))
}

func TestAnArchivedNoteIsHiddenUntilRestored(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Harbor")
	created := newNote(ana, space, map[string]any{"title": "Log"})
	path := "/v1/spaces/" + space + "/notes/" + created.ID
	ana.Do(http.MethodPatch, path, map[string]bool{"archived": true}).Want(http.StatusNoContent)
	refused(t, ana.Do(http.MethodGet, path, nil))
	if hasNote(notesOf(ana, "/v1/spaces/"+space+"/notes"), created.ID) {
		t.Fatal("an archived note is listed")
	}
	ana.Do(http.MethodPatch, path, map[string]bool{"archived": false}).Want(http.StatusNoContent)
	var restored note
	ana.Do(http.MethodGet, path, nil).Want(http.StatusOK).Decode(&restored)
	if restored.LifecycleState != "active" {
		t.Fatalf("a restored note is %q", restored.LifecycleState)
	}
	tagged := ana.Do(http.MethodPatch, path+"/metadata", map[string]any{"shared_tags": []string{"tides", "harbor"}}).Want(http.StatusOK).Map()
	if tagged["id"] != created.ID {
		t.Fatalf("tagging gave %v", tagged)
	}
	ana.Do(http.MethodPatch, path+"/metadata", map[string]any{"shared_tags": []string{strings.Repeat("t", 500)}}).Want(http.StatusBadRequest)
}

func TestNotesStayInsideTheirSpace(t *testing.T) {
	s := apitest.Start(t)
	ana, eve, nobody := s.Person("ana"), s.Person("eve"), s.Anonymous()
	space := ana.Space("Harbor")
	other := ana.Space("Other")
	created := newNote(ana, space, map[string]any{"title": "Secret", "markdown": "Treasure at the pier."})
	path := "/v1/spaces/" + space + "/notes/" + created.ID
	refused(t, eve.Do(http.MethodGet, "/v1/spaces/"+space+"/notes", nil))
	refused(t, eve.Do(http.MethodGet, path, nil))
	refused(t, eve.Do(http.MethodPost, "/v1/spaces/"+space+"/notes", map[string]any{"title": "Mine"}))
	refused(t, eve.Do(http.MethodPut, path+"/content", map[string]string{"markdown": "mine"}))
	refused(t, eve.Do(http.MethodDelete, path, nil))
	refused(t, eve.Do(http.MethodPatch, path, map[string]bool{"archived": true}))
	refused(t, eve.Do(http.MethodPatch, path+"/metadata", map[string]any{"shared_tags": []string{"x"}}))
	refused(t, eve.Do(http.MethodGet, path+"/backlinks", nil))
	refused(t, ana.Do(http.MethodGet, "/v1/spaces/"+other+"/notes/"+created.ID, nil))
	refused(t, ana.Do(http.MethodGet, "/v1/spaces/"+other+"/notes/"+created.ID+"/backlinks", nil))
	refused(t, ana.Do(http.MethodPut, "/v1/spaces/"+other+"/notes/"+created.ID+"/content", map[string]string{"markdown": "x"}))
	nobody.Do(http.MethodGet, "/v1/spaces/"+space+"/notes", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodGet, path, nil).Want(http.StatusUnauthorized)
}

func TestAPrivateNoteIsHiddenFromOtherMembers(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Harbor")
	ana.Invite(space, ben)
	private := newNote(ana, space, map[string]any{"title": "Diary", "markdown": "Dear diary.", "visibility": "private"})
	if hasNote(notesOf(ben, "/v1/spaces/"+space+"/notes"), private.ID) {
		t.Fatal("a private note is listed for another member")
	}
	refused(t, ben.Do(http.MethodGet, "/v1/spaces/"+space+"/notes/"+private.ID, nil))
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/notes/"+private.ID, nil).Want(http.StatusOK)
	ana.Do(http.MethodPut, "/v1/spaces/"+space+"/items/note/"+private.ID+"/visibility", map[string]string{"visibility": "public"}).
		Want(http.StatusOK)
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/notes/"+private.ID, nil).Want(http.StatusOK)
	refused(t, ben.Do(http.MethodPut, "/v1/spaces/"+space+"/items/note/"+private.ID+"/visibility", map[string]string{"visibility": "private"}))
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes", map[string]any{"title": "Odd", "visibility": "secret"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes", map[string]any{"title": "Odd", "markdown": "text", "visibility": "secret"}).
		Want(http.StatusBadRequest)
}
