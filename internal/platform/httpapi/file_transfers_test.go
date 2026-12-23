package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAFileMovesInPartsAndIsConfirmedByTheNextOne(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	first, second := randomBytes(transferPartLimit), randomBytes(100_003)

	sent := w.put(id, 0, first, false)
	got := w.wantBytes(w.get(id, 0), first)
	if got.header.Get("Content-Length") != strconv.Itoa(len(first)) || got.header.Get("X-Misty-Last") != "" ||
		got.header.Get("Cache-Control") != "no-store, no-transform" {
		t.Fatalf("headers = %v", got.header)
	}
	w.quiet(sent)
	reading := w.get(id, 1)
	w.want(sent, http.StatusNoContent, "")
	got = w.takesLast(id, 1, second, reading)
	if got.header.Get("X-Misty-Last") != "1" || got.header.Get("X-Misty-Hash") != testHash {
		t.Fatalf("headers of the last part = %v", got.header)
	}
}

func TestAnEmptyFileIsOneEmptyLastPart(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	if got := w.takesLast(id, 0, nil, w.get(id, 0)); got.header.Get("X-Misty-Last") != "1" || got.header.Get("Content-Length") != "0" {
		t.Fatalf("headers = %v", got.header)
	}
}

func TestOnlyTheTwoDevicesReachATransfer(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	as := func(name, value string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set(name, value) }
	}
	send := func(id string, change func(*http.Request)) <-chan partAnswer {
		return w.request(t.Context(), http.MethodPut, id, 0, strings.NewReader("a"), 1, change)
	}
	read := func(id string, change func(*http.Request)) <-chan partAnswer {
		return w.request(t.Context(), http.MethodGet, id, 0, nil, 0, change)
	}
	w.want(send(id, as("Test-Device", hostTestPhone)), http.StatusForbidden, "wrong_device")
	w.want(send(id, as("Test-Device", hostTestDesk)), http.StatusForbidden, "wrong_device")
	w.want(send(id, as("Test-Device", "")), http.StatusForbidden, "wrong_device")
	w.want(read(id, as("Test-Device", hostTestLaptop)), http.StatusForbidden, "wrong_device")
	w.want(read(id, as("Test-Device", hostTestDesk)), http.StatusForbidden, "wrong_device")
	w.want(send(id, as("Test-User", "bo")), http.StatusNotFound, "unknown_transfer")
	w.want(read(id, as("Test-User", "bo")), http.StatusNotFound, "unknown_transfer")
	w.want(read("unknown", nil), http.StatusNotFound, "unknown_transfer")
	// A device named in a header is never the one that counts.
	w.want(send(id, func(r *http.Request) {
		r.Header.Set("Test-Device", hostTestDesk)
		r.Header.Set(DeviceHeader, hostTestLaptop)
	}), http.StatusForbidden, "wrong_device")
	if err := w.files.stop(id, transferEnd{user: "bo", device: hostTestPhone}); !errors.Is(err, errTransferUnknown) {
		t.Fatalf("another person stopped it: %v", err)
	}
	w.takesLast(id, 0, []byte("a"), w.get(id, 0))
}

func TestAPartNeedsALengthAndFitsIn8MiB(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	w.want(w.request(t.Context(), http.MethodPut, id, 0, io.MultiReader(strings.NewReader("abc")), -1, nil),
		http.StatusLengthRequired, "length_required")
	w.want(w.put(id, 0, make([]byte, transferPartLimit+1), false), http.StatusRequestEntityTooLarge, "too_large")
	for name, change := range map[string]func(*http.Request){
		"no hash": func(r *http.Request) { r.Header.Set("X-Misty-Last", "1") },
		"a bad hash": func(r *http.Request) {
			r.Header.Set("X-Misty-Last", "1")
			r.Header.Set("X-Misty-Hash", testHash[1:]+"g")
		},
		"a bad mark": func(r *http.Request) { r.Header.Set("X-Misty-Last", "yes"); r.Header.Set("X-Misty-Hash", testHash) },
	} {
		if answer := w.wait(w.request(t.Context(), http.MethodPut, id, 0, strings.NewReader("a"), 1, change)); answer.status != http.StatusBadRequest {
			t.Errorf("%s: %v", name, answer)
		}
	}
}

func TestADeviceThatWaitsTooLongIsTold(t *testing.T) {
	w := newTransferWorld(t)
	w.files.wait = 100 * time.Millisecond
	id := w.create()
	w.want(w.get(id, 0), http.StatusRequestTimeout, "waiting")
	w.want(w.put(id, 0, randomBytes(transferPartLimit), false), http.StatusRequestTimeout, "waiting")
	w.until(id, "nobody is left waiting", func(t *fileTransfer) bool { return t.put == nil && t.get == nil && t.move == nil })

	// The reader has the part but doesn't ask for more: the sender offers it again, and learns that it arrived.
	data := randomBytes(1000)
	reading := w.get(id, 0)
	w.want(w.put(id, 0, data, false), http.StatusRequestTimeout, "waiting")
	w.wantBytes(reading, data)
	w.files.wait = 3 * time.Second
	reading = w.get(id, 1)
	w.until(id, "the reader wants the next part", func(t *fileTransfer) bool { return t.wanted == 1 })
	w.want(w.put(id, 0, data, false), http.StatusNoContent, "")
	w.takesLast(id, 1, data, reading)
}

func TestAReaderThatGoesAwayGetsThePartAgain(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	data := randomBytes(transferPartLimit)

	ctx, cancel := context.WithCancel(t.Context())
	body := newSlowBody(data[:transferBuffer*2])
	defer close(body.hang)
	sent := w.request(t.Context(), http.MethodPut, id, 0, body, int64(len(data)), nil)
	reading := w.request(ctx, http.MethodGet, id, 0, nil, 0, nil)
	w.until(id, "the part moves", func(t *fileTransfer) bool { return t.move != nil })
	cancel()
	w.wait(reading)
	w.want(sent, http.StatusConflict, "retry")

	// The reader lost the end of the part, although the server had passed on all of it.
	sent = w.put(id, 0, data, false)
	w.wantBytes(w.get(id, 0), data)
	w.until(id, "the part was passed on", func(t *fileTransfer) bool { return t.passed })
	reading = w.get(id, 0)
	w.want(sent, http.StatusConflict, "retry")
	sent = w.put(id, 0, data, false)
	w.wantBytes(reading, data)
	reading = w.get(id, 1)
	w.want(sent, http.StatusNoContent, "")
	w.want(w.get(id, 0), http.StatusConflict, "wrong_part")
	w.want(reading, http.StatusConflict, "retry")
}

func TestASenderThatGoesAwaySendsThePartAgain(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	data := randomBytes(1 << 20)

	body := newSlowBody(data[:transferBuffer*2])
	reading := w.get(id, 0)
	sent := w.request(t.Context(), http.MethodPut, id, 0, body, int64(len(data)), nil)
	w.until(id, "the part moves", func(t *fileTransfer) bool { return t.move != nil })
	close(body.hang)
	w.wait(sent)
	if answer := w.wait(reading); answer.status == http.StatusOK && answer.err == nil {
		t.Fatalf("a cut part looks whole: %v", answer)
	}
	w.takesLast(id, 0, data, w.get(id, 0))
	// The answer to the last part got lost, so the sender sends it once more. Its reader is done and gone.
	w.want(w.put(id, 0, data, true), http.StatusNoContent, "")
}

func TestASenderThatGoesAwayBeforeTheFirstByteLeavesAClearAnswer(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	conn, err := net.Dial("tcp", w.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "PUT /%s/0 HTTP/1.1\r\nHost: a\r\nTest-User: ana\r\nTest-Device: %s\r\nContent-Length: 5\r\n\r\n", id, hostTestLaptop)
	w.until(id, "the part is offered", func(t *fileTransfer) bool { return t.put != nil })
	_ = conn.Close()
	w.want(w.get(id, 0), http.StatusConflict, "retry")
}

func TestTwoRequestsForTheSamePart(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	data := randomBytes(300_000)

	t.Run("while they wait", func(*testing.T) {
		older := w.get(id, 0)
		w.until(id, "it waits", func(t *fileTransfer) bool { return t.get != nil })
		newer := w.get(id, 0)
		w.want(older, http.StatusConflict, "retry")
		w.takesLast(id, 0, data, newer)
	})
	id = w.create()
	t.Run("both devices while the part moves", func(*testing.T) {
		body := newSlowBody(data[:transferBuffer*2])
		defer close(body.hang)
		olderPut := w.request(t.Context(), http.MethodPut, id, 0, body, int64(len(data)), nil)
		olderGet := w.get(id, 0)
		w.until(id, "the part moves", func(t *fileTransfer) bool { return t.move != nil })
		newerPut := w.put(id, 0, data, true)
		newerGet := w.get(id, 0)
		w.want(olderPut, http.StatusConflict, "retry")
		if answer := w.wait(olderGet); answer.status == http.StatusOK && answer.err == nil {
			t.Fatalf("the older request looks whole: %v", answer)
		}
		// Whichever came first may have met the older request's part, and then asks again.
		get := w.wait(newerGet)
		if get.status == http.StatusConflict || get.err != nil {
			get = w.wait(w.get(id, 0))
		}
		if !bytes.Equal(get.body, data) {
			t.Fatalf("the reader got %v", get)
		}
		w.stop(id, hostTestPhone)
		put := w.wait(newerPut)
		if put.status == http.StatusConflict {
			put = w.wait(w.put(id, 0, data, true))
		}
		if put.status != http.StatusNoContent {
			t.Fatalf("the sender got %v", put)
		}
	})
}

func TestAStopEndsBothSides(t *testing.T) {
	w := newTransferWorld(t)
	stop := func(id string) { t.Helper(); w.stop(id, hostTestPhone) }
	id := w.create()
	sent, reading := w.put(id, 3, randomBytes(transferPartLimit), false), w.get(id, 0)
	w.until(id, "both wait", func(t *fileTransfer) bool { return t.put != nil && t.get != nil })
	stop(id)
	w.want(sent, http.StatusGone, "stopped")
	w.want(reading, http.StatusGone, "stopped")
	w.want(w.get(id, 0), http.StatusGone, "stopped")
	stop(id)

	id = w.create()
	body := newSlowBody(randomBytes(transferBuffer * 2))
	defer close(body.hang)
	sent, reading = w.request(t.Context(), http.MethodPut, id, 0, body, transferPartLimit, nil), w.get(id, 0)
	w.until(id, "the part moves", func(t *fileTransfer) bool { return t.move != nil })
	time.Sleep(50 * time.Millisecond)
	stop(id)
	w.want(sent, http.StatusGone, "stopped")
	if answer := w.wait(reading); answer.err == nil && answer.status == http.StatusOK {
		t.Fatalf("a stopped part looks whole: %v", answer)
	}

	id = w.create()
	empty := newSlowBody(nil)
	defer close(empty.hang)
	sent, reading = w.request(t.Context(), http.MethodPut, id, 0, empty, 10, nil), w.get(id, 0)
	w.until(id, "the part moves", func(t *fileTransfer) bool { return t.move != nil })
	stop(id)
	w.want(sent, http.StatusGone, "stopped")
	w.want(reading, http.StatusGone, "stopped")
}

func TestASignedOutSessionEndsItsTransfers(t *testing.T) {
	w := newTransferWorld(t)
	id, other := w.create(), w.create()
	session := hostTestID("ses_leaving")
	body := newSlowBody(randomBytes(transferBuffer * 2))
	defer close(body.hang)
	sent := w.request(t.Context(), http.MethodPut, id, 0, body, transferPartLimit, nil)
	reading := w.request(t.Context(), http.MethodGet, id, 0, nil, 0, func(r *http.Request) { r.Header.Set("Test-Session", session) })
	w.until(id, "the part moves", func(t *fileTransfer) bool { return t.move != nil })

	realtime := NewRealtimeService(nil, "")
	realtime.transfers = w.files
	realtime.closeSession(session)
	w.want(sent, http.StatusGone, "stopped")
	if answer := w.wait(reading); answer.err == nil && answer.status == http.StatusOK {
		t.Fatalf("a signed-out session got the whole part: %v", answer)
	}
	w.until(other, "the other transfer goes on", func(t *fileTransfer) bool { return !t.over })
	w.want(w.request(t.Context(), http.MethodGet, other, 0, nil, 0, func(r *http.Request) { r.Header.Set("Test-Session", session) }),
		http.StatusGone, "stopped")
}

func TestTransfersEndWithTheServer(t *testing.T) {
	w := newTransferWorld(t)
	id := w.create()
	reading := w.get(id, 0)
	w.until(id, "it waits", func(t *fileTransfer) bool { return t.get != nil })
	realtime := NewRealtimeService(nil, "")
	realtime.transfers = w.files
	realtime.StopWaiting()
	w.want(reading, http.StatusGone, "stopped")
	if _, err := w.files.create("ana", hostTestLaptop, hostTestPhone); !errors.Is(err, errTransferStopped) {
		t.Fatalf("a transfer on a server that stops: %v", err)
	}
}

func TestAPersonHasSixteenOpenTransfers(t *testing.T) {
	w := newTransferWorld(t)
	ids := []string{}
	for range transfersAtOnce {
		ids = append(ids, w.create())
	}
	if _, err := w.files.create("ana", hostTestLaptop, hostTestPhone); !errors.Is(err, errTransferTooMany) {
		t.Fatalf("one more: %v", err)
	}
	if _, err := w.files.create("bo", hostTestLaptop, hostTestPhone); err != nil {
		t.Fatalf("another person is held up: %v", err)
	}
	w.stop(ids[0], hostTestDesk)
	w.create()

	// A last part that may still be asked for again keeps the transfer open, until its reader wants no more.
	sent, reading := w.put(ids[1], 0, []byte("a"), true), w.get(ids[1], 0)
	w.wantBytes(reading, []byte("a"))
	if _, err := w.files.create("ana", hostTestLaptop, hostTestPhone); !errors.Is(err, errTransferTooMany) {
		t.Fatalf("one more while a last part is on its way: %v", err)
	}
	w.want(w.get(ids[1], 1), http.StatusConflict, "wrong_part")
	w.want(sent, http.StatusNoContent, "")
	w.create()
	w.want(w.get(ids[1], 0), http.StatusConflict, "wrong_part")
	seen := map[string]bool{}
	for _, id := range ids {
		if len(id) < 22 || seen[id] {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
}

func TestATransferNobodyTouchesEnds(t *testing.T) {
	w := newTransferWorld(t)
	w.files.idle = 150 * time.Millisecond
	id := w.create()
	w.until(id, "it ended", func(t *fileTransfer) bool { return t != nil && t.over })
	w.want(w.get(id, 0), http.StatusGone, "stopped")
	w.until(id, "it is forgotten", func(t *fileTransfer) bool { return t == nil })
	w.want(w.get(id, 0), http.StatusNotFound, "unknown_transfer")

	w.files.idle = 400 * time.Millisecond
	w.files.wait = 100 * time.Millisecond
	id = w.create()
	for range 8 {
		w.want(w.get(id, 0), http.StatusRequestTimeout, "waiting")
	}
}

func TestAReaderThatHangsHoldsNothingForLong(t *testing.T) {
	w := newTransferWorld(t)
	w.files.limit = 500 * time.Millisecond
	before := runtime.NumGoroutine()
	id := w.create()
	conn, err := net.Dial("tcp", w.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.(*net.TCPConn).SetReadBuffer(4096)
	fmt.Fprintf(conn, "GET /%s/0 HTTP/1.1\r\nHost: a\r\nTest-User: ana\r\nTest-Device: %s\r\n\r\n", id, hostTestPhone)
	started := time.Now()
	w.want(w.put(id, 0, randomBytes(transferPartLimit), false), http.StatusConflict, "retry")
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("the sender waited %v for a reader that hangs", took)
	}
	w.until(id, "nothing is left", func(t *fileTransfer) bool { return t.put == nil && t.get == nil && t.move == nil })
	for range 200 {
		if runtime.NumGoroutine() <= before+3 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%d goroutines, %d before", runtime.NumGoroutine(), before)
}

func TestWhatOnePersonMovesIsPaced(t *testing.T) {
	flow := &transferFlow{}
	started := time.Now()
	for moved := 0; moved < transferBurst+transferRefill/4; moved += transferBuffer {
		if err := flow.take(t.Context(), transferBuffer); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(started); took < 200*time.Millisecond || took > 2*time.Second {
		t.Fatalf("a quarter of a second's worth took %v", took)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for flow.take(ctx, transferBuffer) == nil {
	}

	w := newTransferWorld(t)
	first, second := w.create(), w.create()
	if w.files.open[first].flow != w.files.open[second].flow {
		t.Fatal("two transfers of one person are paced apart")
	}
}

func TestASenderHearsEveryRefusalWhileItIsStillSending(t *testing.T) {
	w := newTransferWorld(t)
	for range 20 {
		started := time.Now()
		w.want(w.put("unknown", 0, make([]byte, transferPartLimit), false), http.StatusNotFound, "unknown_transfer")
		if took := time.Since(started); took > transferLinger/2 {
			t.Fatalf("the refusal took %v", took)
		}
	}
}
