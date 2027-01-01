package realhost

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/config"
)

// windowProgram is the app's own code for a file that several people have open, as a program for Node.
var windowProgram = sync.OnceValues(func() (string, error) {
	dir, err := programs()
	if err != nil {
		return "", err
	}
	checkout, err := filepath.Abs(config.Getenv("MISTY_CHECKOUT"))
	if err != nil {
		return "", err
	}
	program := filepath.Join(dir, "window.mjs")
	if out, err := exec.Command("node", "window/build.mjs", checkout, program).CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the window: %w: %s", err, tail(string(out), 3000))
	}
	return program, nil
})

// withRooms lets the server of a test keep live rooms too, as the real one does.
func (w *world) withRooms() {
	w.Helper()
	rooms, err := app.NewCollabServiceAt(w.server.Database, w.server.LibraryStore, "")
	if err != nil {
		w.Fatal(err)
	}
	w.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rooms.Stop(ctx)
		rooms.Close()
	})
	if err := rooms.Start(w.Context()); err != nil {
		w.Fatal(err)
	}
	rest := w.door.to
	w.door.to = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/collab" || strings.HasPrefix(r.URL.Path, "/v1/collab/") {
			rooms.Router.ServeHTTP(out, r)
			return
		}
		rest.ServeHTTP(out, r)
	})
}

// window is a Note or a board that someone has open.
type window struct {
	*world
	id    string
	in    io.Writer
	mu    sync.Mutex
	ready bool
	saves int
	next  int
	done  map[int]json.RawMessage
}

// shownIn is what a window shows.
type shownIn struct {
	Text, Lost        string
	Connected, Loaded bool
	Unsaved, Editable bool
	Here              int
	Notices           []string
}

// has opens a file in a window of this person. What the server tells the person's app reaches the window too.
func (w *world) has(file, kind string) *window {
	w.Helper()
	program, err := windowProgram()
	if err != nil {
		w.Fatal(err)
	}
	open := &window{world: w, id: file, done: map[int]json.RawMessage{}}
	ctx, cancel := context.WithCancel(w.Context())
	version := w.one(`SELECT current_version::text FROM space_artifacts WHERE id=$1`, file)
	node := exec.CommandContext(ctx, "node", program, w.space, file, kind, version)
	node.Env = append(os.Environ(), "MISTY_ROOMS="+w.base)
	node.Stderr = os.Stderr
	in, err := node.StdinPipe()
	if err != nil {
		w.Fatal(err)
	}
	out, err := node.StdoutPipe()
	if err != nil {
		w.Fatal(err)
	}
	open.in = in
	if err := node.Start(); err != nil {
		w.Fatal(err)
	}
	ear, over := w.listens(w.phone), make(chan struct{})
	go func() {
		defer close(over)
		lines := bufio.NewScanner(out)
		lines.Buffer(nil, 16<<20)
		for lines.Scan() {
			open.hears(lines.Bytes())
		}
	}()
	stop := make(chan struct{})
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		for told := 0; ; {
			ear.mu.Lock()
			news := ear.heard[told:]
			told = len(ear.heard)
			ear.mu.Unlock()
			for _, said := range news {
				open.hearsEvent([]byte(said))
			}
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	w.Cleanup(func() {
		close(stop)
		<-passed
		cancel()
		<-over
		_ = node.Wait()
	})
	return open
}

func (o *window) tell(line map[string]any) {
	raw, _ := json.Marshal(line)
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = o.in.Write(append(raw, '\n'))
}

// hearsEvent passes on what the server tells this person's app about files.
func (o *window) hearsEvent(said []byte) {
	if event := artifactEvent(said); event != nil {
		o.tell(map[string]any{"event": event})
	}
}

// artifactEvent finds the news about a file in a message of the live connection.
func artifactEvent(said []byte) json.RawMessage {
	var message map[string]json.RawMessage
	if json.Unmarshal(said, &message) != nil {
		return nil
	}
	if kind := string(message["type"]); strings.HasPrefix(kind, `"artifact.`) && message["payload"] != nil {
		return said
	}
	for _, inside := range message {
		if found := artifactEvent(inside); found != nil {
			return found
		}
	}
	return nil
}

// hears answers what a window asks, as the native side of the app does.
func (o *window) hears(line []byte) {
	var said struct {
		Ask, File         string
		ID, Version, Done int
		Said              json.RawMessage
	}
	if err := json.Unmarshal(line, &said); err != nil {
		return
	}
	if said.Ask == "" {
		o.mu.Lock()
		o.done[said.Done] = said.Said
		o.mu.Unlock()
		return
	}
	data, err := "", error(nil)
	at := "/spaces/" + o.space + "/artifacts/" + o.id
	switch said.Ask {
	case "ready":
		o.mu.Lock()
		o.ready = true
		o.mu.Unlock()
	case "ticket":
		var ticket struct{ Ticket string }
		err = o.asks(http.MethodPost, "/rooms/tickets", map[string]any{}, &ticket)
		data = ticket.Ticket
	case "read":
		if said.Version > 0 {
			at += fmt.Sprintf("/content?version=%d", said.Version)
		} else {
			at += "/content"
		}
		status, raw := o.send(o.phone, http.MethodGet, at, nil)
		if data = base64.StdEncoding.EncodeToString(raw); status != http.StatusOK {
			err = fmt.Errorf("%d", status)
		}
	case "save":
		raw, _ := base64.StdEncoding.DecodeString(said.File)
		// As the app does: one more than the newest version there is now.
		var now struct {
			Last int `json:"last_version"`
		}
		if err = o.asks(http.MethodGet, at, nil, &now); err == nil {
			var made json.RawMessage
			err = o.asks(http.MethodPost, at+"/versions", map[string]any{"upload_id": o.landedIn(o.space, raw), "version": now.Last + 1}, &made)
			data = string(made)
		}
		o.mu.Lock()
		o.saves++
		o.mu.Unlock()
	}
	answer := map[string]any{"id": said.ID, "data": data}
	if err != nil {
		answer["error"] = err.Error()
	}
	o.tell(answer)
}

func (o *window) asks(method, path string, body, into any) error {
	status, raw := o.send(o.phone, method, path, body)
	if status >= 300 {
		return fmt.Errorf("%d %s", status, tail(string(raw), 200))
	}
	return json.Unmarshal(raw, into)
}

// does has someone do something in the window.
func (o *window) does(order, text string, at int) json.RawMessage {
	o.Helper()
	o.mu.Lock()
	o.next++
	id := o.next
	o.mu.Unlock()
	o.tell(map[string]any{"order": order, "id": id, "text": text, "at": at})
	var said json.RawMessage
	for range 400 {
		o.mu.Lock()
		found, ok := o.done[id]
		o.mu.Unlock()
		if ok {
			return found
		}
		time.Sleep(10 * time.Millisecond)
	}
	o.Fatalf("the window of %s doesn't answer %s", o.person.Username, order)
	return said
}

func (o *window) sees() (shown shownIn) {
	o.Helper()
	_ = json.Unmarshal(o.does("see", "", 0), &shown)
	return shown
}

// shows waits until all of these are in the window.
func (o *window) shows(texts ...string) {
	o.Helper()
	o.until(fmt.Sprintf("%s sees %q", o.person.Username, texts), func() bool {
		now := o.sees().Text
		for _, text := range texts {
			if !strings.Contains(now, text) {
				return false
			}
		}
		return true
	})
}

// misses says that something doesn't get into the window within a few seconds.
func (o *window) misses(text string) bool {
	o.Helper()
	for range 60 {
		if strings.Contains(o.sees().Text, text) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

func (o *window) opens() {
	o.Helper()
	o.until("the file is open", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.ready
	})
}

// board puts an empty board in the Space's Library.
func (w *world) board(name string) string {
	return w.seed("/spaces/"+w.space+"/artifacts", map[string]any{"id": "art_" + uuid.NewString(), "name": name + ".whiteboard",
		"mime": "application/vnd.excalidraw+json", "shared": true, "upload_id": w.landedIn(w.space, []byte(`{"type":"excalidraw","version":2,"elements":[],"files":{}}`))})
}
