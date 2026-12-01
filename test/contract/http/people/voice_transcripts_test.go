package people

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func transcriptBody() map[string]any {
	return map[string]any{
		"title":       " Standup ",
		"source":      map[string]string{"kind": "mic"},
		"language":    "en",
		"duration_ms": 125000,
		"turns": []map[string]any{
			{"speaker": "s1", "start": 0, "end": 4.5, "text": "Morning, everyone."},
			{"speaker": "s2", "start": 5, "end": 3725, "text": "Let's start with the release."},
		},
		"speakers": map[string]string{"s1": "Ana"},
	}
}

func saveTranscript(t *testing.T, p *apitest.Person) string {
	t.Helper()
	id, _ := p.Do(http.MethodPost, "/v1/me/voice/transcripts", transcriptBody()).Want(http.StatusCreated).Map()["id"].(string)
	if id == "" {
		t.Fatal("the transcript has no id")
	}
	return id
}

func TestATranscriptBelongsOnlyToWhoeverSavedIt(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	id := saveTranscript(t, ana)
	var read struct {
		Title    string            `json:"title"`
		Speakers map[string]string `json:"speakers"`
		Turns    []map[string]any  `json:"turns"`
	}
	ana.Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusOK).Decode(&read)
	if read.Title != "Standup" || len(read.Turns) != 2 || read.Speakers["s1"] != "Ana" {
		t.Fatalf("transcript read back %+v", read)
	}
	ben.Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusNotFound)
	ben.Do(http.MethodPatch, "/v1/me/voice/transcripts/"+id, map[string]any{"speakers": map[string]string{"s1": "Mallory"}}).Want(http.StatusNotFound)
	ben.Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]string{"mode": "notes"}).Want(http.StatusNotFound)
	ben.Do(http.MethodDelete, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusOK)
	s.Anonymous().Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/me/voice/transcripts", transcriptBody()).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]string{"mode": "notes"}).Want(http.StatusUnauthorized)
}

func TestATranscriptsSpeakersCanBeRenamedAndItCanBeDeleted(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	id := saveTranscript(t, ana)
	ana.Do(http.MethodPatch, "/v1/me/voice/transcripts/"+id, map[string]any{"speakers": map[string]string{"s1": "Ana", "s2": "Ben"}, "recording_item_id": "rec_1"}).Want(http.StatusNoContent)
	var read struct {
		Speakers        map[string]string `json:"speakers"`
		RecordingItemID string            `json:"recording_item_id"`
	}
	ana.Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusOK).Decode(&read)
	if read.Speakers["s2"] != "Ben" || read.RecordingItemID != "rec_1" {
		t.Fatalf("after renaming %+v", read)
	}
	ana.Do(http.MethodPatch, "/v1/me/voice/transcripts/"+id, map[string]any{}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, "/v1/me/voice/transcripts/"+id, map[string]any{"speakers": map[string]string{"s1": " "}}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, "/v1/me/voice/transcripts/"+id, map[string]any{"speakers": map[string]string{"s1": "Ana"}, "extra": true}).Want(http.StatusBadRequest)
	ana.Do(http.MethodDelete, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPatch, "/v1/me/voice/transcripts/"+id, map[string]any{"speakers": map[string]string{"s1": "Ana"}}).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, "/v1/me/voice/transcripts/not-a-uuid", nil).Want(http.StatusNotFound)
}

func TestATranscriptMustBeWellFormed(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	bad := []func(map[string]any){
		func(b map[string]any) { b["source"] = map[string]string{"kind": "radio"} },
		func(b map[string]any) { b["turns"] = []map[string]any{} },
		func(b map[string]any) {
			b["turns"] = []map[string]any{{"speaker": "s1", "start": 5, "end": 1, "text": "backwards"}}
		},
		func(b map[string]any) { b["title"] = strings.Repeat("t", 201) },
		func(b map[string]any) { b["duration_ms"] = -1 },
		func(b map[string]any) { b["unknown_field"] = "x" },
	}
	for index, change := range bad {
		body := transcriptBody()
		change(body)
		if code := ana.Do(http.MethodPost, "/v1/me/voice/transcripts", body).Code; code != http.StatusBadRequest {
			t.Fatalf("bad transcript %d saved with %d", index, code)
		}
	}
}

func TestNotesFromATranscriptAreWrittenIntoThePersonalSpace(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	id := saveTranscript(t, ana)
	input := ana.Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]string{"mode": "summary", "user_notes": "ship it"}).Want(http.StatusOK).Map()
	if input["on_device"] != true {
		t.Fatalf("notes without a result %v", input)
	}
	request, _ := input["input"].(map[string]any)
	turns, _ := request["turns"].([]any)
	if len(turns) != 2 || turns[0].(map[string]any)["speaker"] != "Ana" {
		t.Fatalf("the notes input does not name speakers: %v", request)
	}
	var written struct {
		NoteID   string `json:"note_id"`
		SpaceID  string `json:"space_id"`
		Title    string `json:"title"`
		Markdown string `json:"markdown"`
	}
	ana.Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]any{"mode": "actions", "result": map[string]any{
		"markdown":    "We agreed to ship.",
		"actionItems": []map[string]string{{"text": "Tag the release", "owner": "Ana"}},
	}}).Want(http.StatusOK).Decode(&written)
	if written.NoteID == "" || written.SpaceID == "" || written.Title != "Standup" {
		t.Fatalf("written note %+v", written)
	}
	ana.Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]any{"mode": "chapters", "note_id": written.NoteID, "result": map[string]any{
		"title": "Standup, chaptered", "markdown": "Two parts.",
		"chapters": []map[string]any{{"start": 3700, "title": "Release", "summary": "Shipping"}},
	}}).Want(http.StatusOK)
	var read struct {
		NoteID string `json:"note_id"`
	}
	ana.Do(http.MethodGet, "/v1/me/voice/transcripts/"+id, nil).Want(http.StatusOK).Decode(&read)
	if read.NoteID != written.NoteID {
		t.Fatalf("the transcript points at note %q, want %q", read.NoteID, written.NoteID)
	}
	ana.Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]string{"mode": "poem"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/me/voice/transcripts/"+id+"/notes", map[string]string{"mode": "notes", "note_id": strings.Repeat("n", 201)}).Want(http.StatusBadRequest)
}
