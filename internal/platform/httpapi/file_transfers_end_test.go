package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestALastPartThatIsLostIsSentAgain(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	data := randomBytes(1000)
	sent := w.put(id, 0, data, true)
	conn, err := net.Dial("tcp", w.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /%s/0 HTTP/1.1\r\nHost: a\r\nTest-User: ana\r\nTest-Device: %s\r\n\r\n", id, hostTestPhone)
	w.until(id, "the part was passed on", func(t *fileTransfer) bool { return t.finished })
	_ = conn.Close()
	w.quiet(sent)

	reading := w.get(id, 0)
	w.want(sent, http.StatusConflict, "retry")
	w.takesLast(id, 0, data, reading)
}

func TestARequestTheReaderGaveUpOnArrivesLate(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	first, second := randomBytes(1000), randomBytes(2000)
	late := func() {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		reading := w.request(ctx, http.MethodGet, id, 0, nil, 0, nil)
		w.until(id, "the part is wanted again", func(t *fileTransfer) bool { return !t.passed })
		cancel()
		w.wait(reading)
		w.until(id, "nobody waits for it", func(t *fileTransfer) bool { return t.get == nil })
	}

	sent := w.put(id, 0, first, false)
	w.wantBytes(w.get(id, 0), first)
	late()
	w.want(sent, http.StatusConflict, "retry")
	reading := w.get(id, 1)
	w.want(w.put(id, 0, first, false), http.StatusNoContent, "")
	w.takesLast(id, 1, second, reading)

	id = w.create()
	sent = w.put(id, 0, first, true)
	w.wantBytes(w.get(id, 0), first)
	late()
	w.want(sent, http.StatusConflict, "retry")
	w.stop(id, hostTestPhone)
	w.want(w.put(id, 0, first, true), http.StatusNoContent, "")

	// This reader still waits for the part when it gives up, so it doesn't have it.
	id = w.create()
	sent = w.put(id, 0, first, true)
	w.wantBytes(w.get(id, 0), first)
	reading = w.get(id, 0)
	w.want(sent, http.StatusConflict, "retry")
	w.stop(id, hostTestPhone)
	w.want(reading, http.StatusGone, "stopped")
	w.want(w.put(id, 0, first, true), http.StatusGone, "stopped")
}

func TestOnlyTheReaderCanSayThatTheLastPartCame(t *testing.T) {
	w := newTransferWorld(t)
	data := randomBytes(1000)
	for _, device := range []string{hostTestLaptop, hostTestDesk} {
		id := w.create()
		sent := w.put(id, 0, data, true)
		w.wantBytes(w.get(id, 0), data)
		w.stop(id, device)
		w.want(sent, http.StatusGone, "stopped")
	}

	// A reader that gives up before it has the part confirms nothing.
	id := w.create()
	w.stop(id, hostTestPhone)
	w.want(w.put(id, 0, data, true), http.StatusGone, "stopped")

	w.files.wait = 100 * time.Millisecond
	id = w.create()
	sent := w.put(id, 0, data, true)
	w.wantBytes(w.get(id, 0), data)
	w.want(sent, http.StatusRequestTimeout, "waiting")
	w.want(w.put(id, 0, data, true), http.StatusRequestTimeout, "waiting")
}

// steadyBody sends some bytes at a fixed pace.
type steadyBody struct {
	left, perSecond int
}

func (b *steadyBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.left, 32<<10)
	time.Sleep(time.Duration(n) * time.Second / time.Duration(b.perSecond))
	b.left -= n
	return n, nil
}

func TestAPartTooLargeForTheLineIsToldApart(t *testing.T) {
	w := newTransferWorld(t)
	w.files.limit = 900 * time.Millisecond
	id := w.create()
	send := func(size int) <-chan partAnswer {
		return w.request(t.Context(), http.MethodPut, id, 0, &steadyBody{left: size, perSecond: 4 << 20}, int64(size), nil)
	}
	reading := w.get(id, 0)
	w.want(send(transferPartLimit), http.StatusRequestTimeout, "too_slow")
	if answer := w.wait(reading); answer.err == nil {
		t.Fatalf("a cut part looks whole: %v", answer)
	}
	reading = w.get(id, 0)
	sent := send(transferPartLimit / 8)
	if answer := w.wait(reading); answer.err != nil || len(answer.body) != transferPartLimit/8 {
		t.Fatalf("a smaller part: %v", answer)
	}
	reading = w.get(id, 1)
	w.want(sent, http.StatusNoContent, "")

	// This reader waited so long that the part had little time. It can do better with a fresh start.
	time.Sleep(600 * time.Millisecond)
	w.want(w.request(t.Context(), http.MethodPut, id, 1, &steadyBody{left: transferPartLimit, perSecond: 4 << 20}, transferPartLimit, nil),
		http.StatusConflict, "retry")
	w.wait(reading)
}

func TestReadingAPartEndsInTime(t *testing.T) {
	w := newTransferWorld(t)
	w.files.wait, w.files.limit = 500*time.Millisecond, 900*time.Millisecond
	id := w.create()
	started := time.Now()
	reading := w.get(id, 0)
	time.Sleep(400 * time.Millisecond)
	body := newSlowBody(make([]byte, transferBuffer))
	defer close(body.hang)
	w.request(t.Context(), http.MethodPut, id, 0, body, transferPartLimit, nil)
	w.wait(reading)
	if took := time.Since(started); took > 1150*time.Millisecond {
		t.Fatalf("a request with a limit of %v took %v", w.files.limit, took)
	}
}

func TestOnePersonOpensOnlySoManyTransfers(t *testing.T) {
	w := newTransferWorld(t)
	for range transferCreateBurst {
		w.stop(w.create(), hostTestDesk)
	}
	refused := false
	for range transferCreateRefill {
		id, err := w.files.create("ana", hostTestLaptop, hostTestPhone)
		if refused = errors.Is(err, errTransferTooOften); refused {
			break
		}
		w.stop(id, hostTestDesk)
	}
	if !refused {
		t.Fatal("one person may open transfers without end")
	}
	if _, err := w.files.create("bo", hostTestLaptop, hostTestPhone); err != nil {
		t.Fatalf("another person is held up: %v", err)
	}
	rec := httptest.NewRecorder()
	writeTransferError(rec, errTransferTooOften)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("answered %d, %v", rec.Code, rec.Header())
	}
}
