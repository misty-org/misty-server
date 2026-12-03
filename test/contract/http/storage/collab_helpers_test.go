package storage

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/collab/ydoc"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func startCollab(t *testing.T, s *apitest.Server) *app.CollabService {
	t.Helper()
	return startCollabAt(t, s, "")
}

func startCollabAt(t *testing.T, s *apitest.Server, self string) *app.CollabService {
	t.Helper()
	service, err := app.NewCollabServiceAt(s.Database, s.LibraryStore, self)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		service.Stop(ctx)
		service.Close()
	})
	return service
}

func roomPath(spaceID, key string) string {
	return "/v1/collab/rooms/" + spaceID + "/" + key
}

func collabCall(service *app.CollabService, method, path, token, contentType string, body []byte) *httptest.ResponseRecorder {
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request := httptest.NewRequest(method, path, reader)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	recorder := httptest.NewRecorder()
	service.Router.ServeHTTP(recorder, request)
	return recorder
}

func textUpdate(t *testing.T, name, text string) []byte {
	t.Helper()
	doc := ydoc.New(true)
	defer doc.Destroy()
	if err := doc.Change(nil, func(tx *ydoc.Tx) { tx.Text(name).Insert(tx, 0, text, nil) }); err != nil {
		t.Fatal(err)
	}
	update, err := doc.Update()
	if err != nil {
		t.Fatal(err)
	}
	return update
}

func fileTextUpdate(t *testing.T, loadedFrom float64, text string) []byte {
	t.Helper()
	doc := ydoc.New(true)
	defer doc.Destroy()
	if err := doc.Change(nil, func(tx *ydoc.Tx) {
		tx.Map("misty:file").Set(tx, "loaded", loadedFrom)
		tx.Text("text").Insert(tx, 0, text, nil)
	}); err != nil {
		t.Fatal(err)
	}
	update, err := doc.Update()
	if err != nil {
		t.Fatal(err)
	}
	return update
}

func roomText(t *testing.T, service *app.CollabService, token, spaceID, key, name string) string {
	t.Helper()
	response := collabCall(service, http.MethodGet, roomPath(spaceID, key), token, "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read room = %d %s", response.Code, response.Body.String())
	}
	doc, err := ydoc.Load(response.Body.Bytes(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Destroy()
	text, err := doc.Text(name)
	if err != nil {
		t.Fatal(err)
	}
	return text.String()
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(400 * time.Millisecond)
	}
}

func readEvent(t *testing.T, lines func() (string, bool)) (string, string) {
	t.Helper()
	event, data := "", []string{}
	for {
		line, ok := lines()
		if !ok {
			t.Fatal("the stream ended before an event")
		}
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: "))
		case line == "" && event != "":
			return event, strings.Join(data, "\n")
		}
	}
}
