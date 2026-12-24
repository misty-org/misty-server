package api

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	transferPartLimit = 8 << 20
	transferBuffer    = 64 << 10
	transfersAtOnce   = 16
	// What one person may move each second, over all their transfers.
	transferRefill = 32 << 20
	transferBurst  = 4 << 20
	// How many transfers one person may open, at once and each second. Each item has its own.
	transferCreateBurst  = 100
	transferCreateRefill = 10
)

type transferRefusal struct {
	status int
	code   string
}

func (r *transferRefusal) Error() string { return r.code }

var (
	errTransferWaiting   = &transferRefusal{http.StatusRequestTimeout, "waiting"}
	errTransferTooSlow   = &transferRefusal{http.StatusRequestTimeout, "too_slow"}
	errTransferRetry     = &transferRefusal{http.StatusConflict, "retry"}
	errTransferWrongPart = &transferRefusal{http.StatusConflict, "wrong_part"}
	errTransferStopped   = &transferRefusal{http.StatusGone, "stopped"}
	errTransferUnknown   = &transferRefusal{http.StatusNotFound, "unknown_transfer"}
	errTransferDevice    = &transferRefusal{http.StatusForbidden, "wrong_device"}
	errTransferNoLength  = &transferRefusal{http.StatusLengthRequired, "length_required"}
	errTransferTooLarge  = &transferRefusal{http.StatusRequestEntityTooLarge, "too_large"}
	errTransferTooMany   = &transferRefusal{http.StatusTooManyRequests, "too_many_transfers"}
	errTransferTooOften  = &transferRefusal{http.StatusTooManyRequests, "rate_limited"}
)

// transferEnd is who sends or reads a part, taken from the session and never from the request.
type transferEnd struct {
	user, device, session string
}

// fileTransfers holds the open transfers of this process. A transfer has no copy of what it moves: a part goes from
// the request that sends it straight into the answer to the request that reads it.
type fileTransfers struct {
	// How long a request waits for the other device, how long it may take in all, and how long a transfer may rest.
	wait, limit, idle time.Duration
	onRemove          func(id string)

	mu      sync.Mutex
	open    map[string]*fileTransfer
	created hostBuckets
	stopped bool
}

// fileTransfer is guarded by fileTransfers.mu.
//
// Its reader leads. Asking for a part says that every part before it has arrived, so a sent part is confirmed when
// the reader asks for the next one and sent again when the reader asks for the same one. After the last part the
// reader ends the transfer, which confirms that one. Bytes that left the server may still be lost on the way.
type fileTransfer struct {
	id, user, from, to string
	flow               *transferFlow
	sessions           map[string]bool
	timer              *time.Timer
	// changed is closed and replaced whenever something here changes.
	changed chan struct{}
	over    bool

	started bool
	wanted  int
	// passed says that all of the wanted part was handed to the reader's connection, and that the reader hasn't asked
	// for it again.
	passed bool
	// given and finished say that this happened at least once, finished only for the last part. A request that the
	// reader gave up on can arrive after the one that got the part, so asking again takes neither back.
	given, finished bool
	// done says that the reader wants no more parts.
	done bool

	put  *transferPut
	get  *transferGet
	move *transferMove
}

// transferPut is a request that sends a part, transferGet one that waits to read a part. A newer request of the same
// device takes the place of an older one, whose connection is usually gone.
type transferPut struct {
	part, size int
	last       bool
	hash       string
	body       io.Reader
	control    *http.ResponseController
	until      time.Time
	replaced   bool
	move       *transferMove
}

type transferGet struct {
	until    time.Time
	replaced bool
}

// transferMove is a part on its way from one request to the other. The reading request copies it, and the sending
// one must not return before done is closed.
type transferMove struct {
	part  int
	ctx   context.Context
	stop  context.CancelFunc
	until time.Time
	done  chan struct{}
	whole bool
	// moved is when bytes last went through. slow says that they still did when a full turn was over.
	moved time.Time
	slow  bool
}

func newFileTransfers() *fileTransfers {
	return &fileTransfers{wait: 50 * time.Second, limit: 90 * time.Second, idle: 10 * time.Minute,
		open: map[string]*fileTransfer{}, created: hostBuckets{burst: transferCreateBurst, refill: transferCreateRefill}}
}

func (t *fileTransfer) signal() {
	close(t.changed)
	t.changed = make(chan struct{})
}

// arrivedLocked tells whether the reader has said that it has all of a part.
func (t *fileTransfer) arrivedLocked(part int) bool {
	return t.started && (t.wanted > part || t.wanted == part && t.finished && t.done)
}

func (f *fileTransfers) create(user, from, to string) (string, error) {
	id, _, err := randomToken()
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		return "", errTransferStopped
	}
	count, flow := 0, &transferFlow{}
	for _, other := range f.open {
		if other.user != user {
			continue
		}
		flow = other.flow
		if !other.over && (!other.finished || !other.done) {
			count++
		}
	}
	if count >= transfersAtOnce {
		return "", errTransferTooMany
	}
	if !f.created.take(user, time.Now()) {
		return "", errTransferTooOften
	}
	t := &fileTransfer{id: id, user: user, from: from, to: to, flow: flow, sessions: map[string]bool{}, changed: make(chan struct{})}
	t.timer = time.AfterFunc(f.idle, func() { f.rested(t) })
	f.open[id] = t
	return id, nil
}

// rested ends a transfer nobody touched. An ended one is kept as long again, so that a device that comes back hears
// that it stopped.
func (f *fileTransfers) rested(t *fileTransfer) {
	removed := false
	f.mu.Lock()
	if t.over {
		delete(f.open, t.id)
		removed = true
	} else {
		f.endLocked(t)
	}
	onRemove := f.onRemove
	f.mu.Unlock()
	if removed && onRemove != nil {
		onRemove(t.id)
	}
}

func (f *fileTransfers) endLocked(t *fileTransfer) {
	if t.over {
		return
	}
	t.over = true
	if t.move != nil {
		t.move.stop()
	}
	t.signal()
	t.timer.Reset(f.idle)
}

func (f *fileTransfers) stop(id string, end transferEnd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.open[id]
	if t == nil || t.user != end.user {
		return errTransferUnknown
	}
	if !t.over && end.device == t.to && t.get == nil {
		t.done = true
	}
	f.endLocked(t)
	return nil
}

func (f *fileTransfers) stopAll() {
	f.mu.Lock()
	f.stopped = true
	ids := make([]string, 0, len(f.open))
	for id, t := range f.open {
		f.endLocked(t)
		ids = append(ids, id)
	}
	onRemove := f.onRemove
	f.mu.Unlock()
	if onRemove != nil {
		for _, id := range ids {
			onRemove(id)
		}
	}
}

// endSession ends every transfer that a session which was signed out sent or read parts of.
func (f *fileTransfers) endSession(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.open {
		if t.sessions[session] {
			f.endLocked(t)
		}
	}
}

// joinLocked finds a transfer for the device at one end of it. One that is over comes with errTransferStopped.
func (f *fileTransfers) joinLocked(id string, end transferEnd, sends bool) (*fileTransfer, error) {
	t := f.open[id]
	if t == nil || t.user != end.user {
		return nil, errTransferUnknown
	}
	device := t.to
	if sends {
		device = t.from
	}
	if end.device == "" || end.device != device {
		return nil, errTransferDevice
	}
	// A session that ended a moment ago may have been checked before, and endSession has already run.
	if accounts.SessionRevoked(end.session) {
		return nil, errTransferStopped
	}
	if t.over {
		return t, errTransferStopped
	}
	t.sessions[end.session] = true
	t.timer.Reset(f.idle)
	return t, nil
}

// await runs check under the lock each time the transfer changes, until check is done or refuses.
func (f *fileTransfers) await(ctx context.Context, t *fileTransfer, until time.Time, check func() (bool, error)) error {
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	for {
		f.mu.Lock()
		if t.over {
			f.mu.Unlock()
			return errTransferStopped
		}
		done, err := check()
		changed := t.changed
		f.mu.Unlock()
		if done || err != nil {
			return err
		}
		select {
		case <-changed:
		case <-timer.C:
			return errTransferWaiting
		case <-ctx.Done():
			return errTransferWaiting
		}
	}
}

// send offers a part and returns nil once the reader has it.
func (f *fileTransfers) send(ctx context.Context, id string, end transferEnd, p *transferPut) error {
	f.mu.Lock()
	t, err := f.joinLocked(id, end, true)
	if err != nil {
		arrived := t != nil && t.arrivedLocked(p.part)
		f.mu.Unlock()
		if !arrived {
			return err
		}
		p.discard()
		return nil
	}
	if old := t.put; old != nil {
		old.replaced = true
		if old.move != nil {
			old.move.stop()
		}
	}
	t.put = p
	t.signal()
	f.mu.Unlock()

	arrived := false
	err = f.await(ctx, t, time.Now().Add(f.wait), func() (bool, error) {
		if p.replaced {
			return false, errTransferRetry
		}
		arrived = t.arrivedLocked(p.part)
		return arrived || p.move != nil, nil
	})
	f.mu.Lock()
	move := p.move
	if move == nil {
		t.leaveLocked(p)
		arrived = arrived || t.arrivedLocked(p.part)
	}
	f.mu.Unlock()
	if move == nil {
		if arrived {
			p.discard()
			return nil
		}
		return err
	}
	<-move.done
	if move.whole {
		err = f.await(ctx, t, earlier(time.Now().Add(f.wait), p.until), func() (bool, error) {
			if t.arrivedLocked(p.part) {
				return true, nil
			}
			if p.replaced || !t.passed {
				return false, errTransferRetry
			}
			return false, nil
		})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t.leaveLocked(p)
	switch {
	case t.arrivedLocked(p.part):
		return nil
	case t.over:
		return errTransferStopped
	case move.whole:
		return err
	case move.slow:
		return errTransferTooSlow
	default:
		return errTransferRetry
	}
}

// discard reads the part to its end, because a sender may look for its answer only after the last byte.
func (p *transferPut) discard() { _, _ = io.Copy(io.Discard, p.body) }

func (t *fileTransfer) leaveLocked(p *transferPut) {
	if t.put == p {
		t.put = nil
	}
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// receive waits for a part and writes it to w, until the given time at most. It returns an error only while w is
// still untouched.
func (f *fileTransfers) receive(w http.ResponseWriter, r *http.Request, id string, end transferEnd, part int, until time.Time) error {
	f.mu.Lock()
	t, err := f.joinLocked(id, end, false)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	g := &transferGet{until: until}
	if t.get != nil {
		t.get.replaced = true
	}
	t.get = g
	if t.move != nil && t.move.part == part {
		t.move.stop()
	}
	t.signal()
	f.mu.Unlock()

	var p *transferPut
	err = f.await(r.Context(), t, time.Now().Add(f.wait), func() (bool, error) {
		if g.replaced {
			return false, errTransferRetry
		}
		// The reader can have all of a part, and ask for the next one, a moment before the server knows it.
		if t.move != nil {
			return false, nil
		}
		if t.finished && part == t.wanted+1 {
			t.done = true
			t.signal()
		}
		if t.started && (t.arrivedLocked(part) || part != t.wanted && (part != t.wanted+1 || !t.given || t.finished)) {
			return false, errTransferWrongPart
		}
		if !t.started || part != t.wanted {
			t.started, t.wanted, t.passed, t.given, t.finished = true, part, false, false, false
			t.signal()
		} else if t.passed {
			t.passed = false
			t.signal()
		}
		if t.put == nil || t.put.part != part || t.put.move != nil {
			return false, nil
		}
		p = t.put
		move := &transferMove{part: part, until: earlier(p.until, g.until), done: make(chan struct{})}
		move.ctx, move.stop = context.WithDeadline(r.Context(), move.until)
		p.move, t.move, t.get = move, move, nil
		t.signal()
		return true, nil
	})
	if p == nil {
		f.mu.Lock()
		if t.get == g {
			t.get = nil
		}
		f.mu.Unlock()
		return err
	}
	defer p.move.stop()
	began := time.Now()
	touched, whole := t.flow.pass(w, p)
	// Only a part that had most of the time and kept moving was too large for the line. Any other gets further when
	// it is tried again.
	p.move.slow = !whole && !time.Now().Before(p.move.until) &&
		p.move.until.Sub(began) >= f.limit*2/3 && time.Since(p.move.moved) <= f.limit/3
	f.mu.Lock()
	defer f.mu.Unlock()
	t.move = nil
	p.move.whole, t.passed = whole, whole
	t.given, t.finished = t.given || whole, t.finished || whole && p.last
	t.timer.Reset(f.idle)
	t.signal()
	close(p.move.done)
	switch {
	case touched:
		return nil
	case t.over:
		return errTransferStopped
	default:
		return errTransferRetry
	}
}
