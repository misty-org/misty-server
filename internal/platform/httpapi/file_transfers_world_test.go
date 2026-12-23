package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testHash = "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262"

type transferWorld struct {
	*testing.T
	files  *fileTransfers
	server *httptest.Server
}

// newTransferWorld serves the part routes over real connections. The headers stand for what the session says.
func newTransferWorld(t *testing.T) *transferWorld {
	t.Helper()
	files := newFileTransfers()
	files.wait, files.limit = 3*time.Second, 6*time.Second
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		part, _ := strconv.Atoi(parts[1])
		end := transferEnd{user: r.Header.Get("Test-User"), device: r.Header.Get("Test-Device"), session: r.Header.Get("Test-Session")}
		if r.Method == http.MethodPut {
			files.sendPart(w, r, parts[0], end, part)
		} else {
			files.receivePart(w, r, parts[0], end, part)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(files.stopAll)
	return &transferWorld{T: t, files: files, server: server}
}

func (w *transferWorld) create() string {
	w.Helper()
	id, err := w.files.create("ana", hostTestLaptop, hostTestPhone)
	if err != nil {
		w.Fatal(err)
	}
	return id
}

type partAnswer struct {
	status int
	code   string
	header http.Header
	body   []byte
	err    error
}

func (a partAnswer) String() string {
	return fmt.Sprintf("%d %q, %d bytes, %v", a.status, a.code, len(a.body), a.err)
}

func (w *transferWorld) request(ctx context.Context, method, id string, part int, body io.Reader, size int64, change func(*http.Request)) <-chan partAnswer {
	answered := make(chan partAnswer, 1)
	request, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("%s/%s/%d", w.server.URL, id, part), body)
	if err != nil {
		w.Fatal(err)
	}
	request.ContentLength = size
	request.Header.Set("Test-User", "ana")
	request.Header.Set("Test-Device", hostTestPhone)
	if method == http.MethodPut {
		request.Header.Set("Test-Device", hostTestLaptop)
	}
	request.Header.Set("Test-Session", "ses_"+request.Header.Get("Test-Device"))
	if change != nil {
		change(request)
	}
	go func() {
		transport := &http.Transport{DisableKeepAlives: true}
		response, err := transport.RoundTrip(request)
		if err != nil {
			answered <- partAnswer{err: err}
			return
		}
		defer response.Body.Close()
		answer := partAnswer{status: response.StatusCode, header: response.Header}
		answer.body, answer.err = io.ReadAll(response.Body)
		var refused struct{ Code string }
		if response.StatusCode >= 400 && json.Unmarshal(answer.body, &refused) == nil {
			answer.code = refused.Code
		}
		answered <- answer
	}()
	return answered
}

func (w *transferWorld) put(id string, part int, data []byte, last bool) <-chan partAnswer {
	return w.request(w.Context(), http.MethodPut, id, part, bytes.NewReader(data), int64(len(data)), func(r *http.Request) {
		if last {
			r.Header.Set("X-Misty-Last", "1")
			r.Header.Set("X-Misty-Hash", testHash)
		}
	})
}

func (w *transferWorld) get(id string, part int) <-chan partAnswer {
	return w.request(w.Context(), http.MethodGet, id, part, nil, 0, nil)
}

// stop ends a transfer as DELETE from device does.
func (w *transferWorld) stop(id, device string) {
	w.Helper()
	if err := w.files.stop(id, transferEnd{user: "ana", device: device}); err != nil {
		w.Fatal(err)
	}
}

// takesLast sends the last part to a reader that waits for it, and has the reader say that it came.
func (w *transferWorld) takesLast(id string, part int, data []byte, reading <-chan partAnswer) partAnswer {
	w.Helper()
	sent := w.put(id, part, data, true)
	got := w.wantBytes(reading, data)
	w.stop(id, hostTestPhone)
	w.want(sent, http.StatusNoContent, "")
	return got
}

func (w *transferWorld) wait(answered <-chan partAnswer) partAnswer {
	w.Helper()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(15 * time.Second):
		w.Fatal("the request got no answer")
		return partAnswer{}
	}
}

func (w *transferWorld) want(answered <-chan partAnswer, status int, code string) partAnswer {
	w.Helper()
	answer := w.wait(answered)
	if answer.status != status || answer.code != code {
		w.Fatalf("answered %v, want %d %q", answer, status, code)
	}
	return answer
}

func (w *transferWorld) wantBytes(answered <-chan partAnswer, data []byte) partAnswer {
	w.Helper()
	answer := w.wait(answered)
	if answer.status != http.StatusOK || answer.err != nil || !bytes.Equal(answer.body, data) {
		w.Fatalf("answered %v, want %d bytes", answer, len(data))
	}
	return answer
}

func (w *transferWorld) quiet(answered <-chan partAnswer) {
	w.Helper()
	select {
	case answer := <-answered:
		w.Fatalf("answered too early: %v", answer)
	case <-time.After(100 * time.Millisecond):
	}
}

// until waits for something to be true of a transfer.
func (w *transferWorld) until(id, what string, check func(*fileTransfer) bool) {
	w.Helper()
	for range 1000 {
		w.files.mu.Lock()
		ok := check(w.files.open[id])
		w.files.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	w.Fatalf("never saw that %s", what)
}

func randomBytes(size int) []byte {
	data := make([]byte, size)
	_, _ = rand.Read(data)
	return data
}

// slowBody sends start and then waits, as a device whose connection hangs.
type slowBody struct {
	start *bytes.Reader
	hang  chan struct{}
}

func newSlowBody(start []byte) *slowBody {
	return &slowBody{start: bytes.NewReader(start), hang: make(chan struct{})}
}

func (b *slowBody) Read(p []byte) (int, error) {
	if n, err := b.start.Read(p); err == nil {
		return n, nil
	}
	<-b.hang
	return 0, errors.New("the connection is gone")
}
