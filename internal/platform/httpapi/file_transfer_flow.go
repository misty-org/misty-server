package api

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	transferLastHeader = "X-Misty-Last"
	transferHashHeader = "X-Misty-Hash"
	transferAnswerTime = 10 * time.Second
	transferLinger     = 3 * time.Second
)

// transferFlow keeps what one person moves within transferRefill, over all their transfers.
type transferFlow struct {
	mu     sync.Mutex
	bucket hostBucket
}

func (f *transferFlow) take(ctx context.Context, size int) error {
	for {
		f.mu.Lock()
		ok := f.bucket.take(float64(size), transferBurst, transferRefill, time.Now())
		f.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// pass copies a part from the request that sends it into w. It says whether w was touched, and whether all of the
// part went out. When the move is stopped, it ends the reads and writes that block, on both connections.
func (f *transferFlow) pass(w http.ResponseWriter, p *transferPut) (touched, whole bool) {
	control, unblocked := http.NewResponseController(w), make(chan struct{})
	_ = control.SetWriteDeadline(p.move.until)
	keep := context.AfterFunc(p.move.ctx, func() {
		defer close(unblocked)
		past := time.Unix(1, 0)
		_ = p.control.SetReadDeadline(past)
		_ = control.SetWriteDeadline(past)
	})
	touched, whole = f.copy(w, control, p)
	if !keep() {
		<-unblocked
	}
	if !touched {
		_ = control.SetWriteDeadline(time.Now().Add(transferAnswerTime))
	}
	return touched, whole
}

func (f *transferFlow) copy(w http.ResponseWriter, control *http.ResponseController, p *transferPut) (touched, whole bool) {
	buffer := make([]byte, min(p.size, transferBuffer))
	for left := p.size; ; {
		chunk := buffer[:min(left, len(buffer))]
		if _, err := io.ReadFull(p.body, chunk); err != nil {
			return touched, false
		}
		if f.take(p.move.ctx, len(chunk)) != nil {
			return touched, false
		}
		if !touched {
			touched = true
			header := w.Header()
			header.Set("Content-Type", "application/octet-stream")
			header.Set("Content-Length", strconv.Itoa(p.size))
			header.Set("Cache-Control", "no-store, no-transform")
			header.Set("X-Content-Type-Options", "nosniff")
			if p.last {
				header.Set(transferLastHeader, "1")
				header.Set(transferHashHeader, p.hash)
			}
			w.WriteHeader(http.StatusOK)
		}
		if _, err := w.Write(chunk); err != nil {
			return true, false
		}
		p.move.moved = time.Now()
		if left -= len(chunk); left == 0 {
			return true, control.Flush() == nil
		}
	}
}

func (f *fileTransfers) has(id string) bool {
	if f == nil || id == "" {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open[id] != nil
}

func (f *fileTransfers) remove(id string) {
	if f == nil || id == "" {
		return
	}
	f.mu.Lock()
	t := f.open[id]
	if t != nil {
		if t.timer != nil {
			t.timer.Stop()
		}
		if !t.over {
			t.over = true
			if t.move != nil {
				t.move.stop()
			}
			t.signal()
		}
		delete(f.open, id)
	}
	f.mu.Unlock()
}
