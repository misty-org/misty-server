package realhost

import (
	"net/http"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
)

// ear is a device of a person that is open, and hears what the server tells it at once.
type ear struct {
	mu    sync.Mutex
	heard []string
	gone  bool
}

// listens opens the live connection of a person's device, as Misty does.
func (w *world) listens(on *device) *ear {
	w.Helper()
	var ticket struct{ Ticket string }
	w.ask(on, http.MethodPost, "/realtime/tickets", map[string]any{}, &ticket)
	connection, answer, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(w.base, "http")+"/realtime?ticket="+ticket.Ticket, nil)
	if err != nil {
		w.Fatal(err)
	}
	_ = answer.Body.Close()
	e := &ear{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, said, err := connection.ReadMessage()
			e.mu.Lock()
			if e.gone = err != nil; !e.gone {
				e.heard = append(e.heard, string(said))
			}
			e.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	w.Cleanup(func() {
		_ = connection.Close()
		<-done
	})
	return e
}

// got counts what was heard that has all of these texts in it.
func (e *ear) got(texts ...string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, said := range e.heard {
		has := true
		for _, text := range texts {
			has = has && strings.Contains(said, text)
		}
		if has {
			n++
		}
	}
	return n
}

// closed says that the server refuses a person something, in a way that doesn't tell whether it is there.
func (w *world) closed(method, path string, body any) {
	w.Helper()
	if status, said := w.send(w.phone, method, path, body); status != http.StatusNotFound && status != http.StatusForbidden {
		w.Errorf("%s can %s %s: %d %s", w.person.Username, method, path, status, tail(string(said), 300))
	}
}
