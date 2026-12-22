package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func collabCall(service *app.CollabService, method, path string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	service.Router.ServeHTTP(recorder, httptest.NewRequest(method, path, http.NoBody))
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
