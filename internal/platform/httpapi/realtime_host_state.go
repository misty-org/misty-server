package api

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const hostReplayKeep = 1 << 16

type hostBucket struct {
	tokens float64
	at     time.Time
}

func (b *hostBucket) take(cost, burst, refill float64, now time.Time) bool {
	if b.at.IsZero() {
		b.tokens = burst
	} else {
		b.tokens += now.Sub(b.at).Seconds() * refill
		if b.tokens > burst {
			b.tokens = burst
		}
	}
	b.at = now
	if b.tokens < cost {
		return false
	}
	b.tokens -= cost
	return true
}

// hostBuckets limits each of many sessions or people on its own. The count outlives their connections, because a
// request over HTTP is a connection of its own.
type hostBuckets struct {
	burst, refill float64
	buckets       map[string]*hostBucket
	swept         time.Time
}

// refilled is how long one has to be quiet until its limit is as good as new.
func (b *hostBuckets) refilled() time.Duration {
	return time.Duration(b.burst / b.refill * float64(time.Second))
}

func (b *hostBuckets) take(id string, now time.Time) bool {
	if now.Sub(b.swept) > time.Minute {
		b.swept = now
		for other, bucket := range b.buckets {
			if now.Sub(bucket.at) > b.refilled() {
				delete(b.buckets, other)
			}
		}
	}
	bucket := b.buckets[id]
	if bucket == nil {
		if b.buckets == nil {
			b.buckets = map[string]*hostBucket{}
		}
		bucket = &hostBucket{}
		b.buckets[id] = bucket
	}
	return bucket.take(1, b.burst, b.refill, now)
}

type hostControl struct {
	mu      sync.Mutex
	asked   map[string]*time.Timer
	given   map[string]string
	readers map[string]string
	writers map[string]string
	flows   map[string]*hostBucket
	parts   map[string]*hostParts
	replay  *security.ReplayCache
	target  func(context.Context, string, string) (db.HostTarget, error)
	notify  func(context.Context, []byte) error
	// secondFactor tells whether a person has two-factor authentication on.
	secondFactor func(context.Context, string) (bool, error)
	// requests, fileRequests and projectRequests limit what a session asks computers for.
	requests, fileRequests, projectRequests hostBuckets
}

func newHostControl(database *db.Database) *hostControl {
	hosts := &hostControl{
		asked: map[string]*time.Timer{}, given: map[string]string{}, readers: map[string]string{},
		writers: map[string]string{}, flows: map[string]*hostBucket{}, parts: map[string]*hostParts{},
		replay:          security.NewReplayCache(hostReplayKeep),
		requests:        hostBuckets{burst: hostRequestBurst, refill: hostRequestRefill},
		fileRequests:    hostBuckets{burst: hostFileRequestBurst, refill: hostFileRequestRefill},
		projectRequests: hostBuckets{burst: hostProjectRequestBurst, refill: hostProjectRequestRefill},
	}
	if database != nil {
		hosts.target = database.HostControlTarget
		hosts.notify = database.NotifyHostControl
		hosts.secondFactor = func(ctx context.Context, userID string) (bool, error) {
			return secondFactorOn(ctx, database, userID)
		}
	}
	return hosts
}

func hostKey(connectionID, id string) string { return connectionID + "\x00" + id }

func (h *hostControl) countLocked(entries map[string]string, connectionID string) int {
	count, prefix := 0, connectionID+"\x00"
	for key := range entries {
		if strings.HasPrefix(key, prefix) {
			count++
		}
	}
	return count
}

// allowRequest counts Files and the Editor apart from the rest. A folder full of pictures asks for each of them, and
// typing sends every change. Neither must keep the person from stopping an agent.
func (h *hostControl) allowRequest(sessionID, op string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if hostFilesOpPattern.MatchString(op) {
		return h.fileRequests.take(sessionID, time.Now())
	}
	if hostProjectOps[op] {
		return h.projectRequests.take(sessionID, time.Now())
	}
	return h.requests.take(sessionID, time.Now())
}

func (h *hostControl) allowStreamBytes(connectionID string, size int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	bucket := h.flows[connectionID]
	if bucket == nil {
		bucket = &hostBucket{}
		h.flows[connectionID] = bucket
	}
	return bucket.take(float64(size), hostStreamBurst, hostStreamRefill, time.Now())
}

func (h *hostControl) ask(connectionID, requestID string, expired func(string, string)) string {
	key := hostKey(connectionID, requestID)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.asked[key] != nil {
		return "duplicate"
	}
	count, prefix := 0, connectionID+"\x00"
	for other := range h.asked {
		if strings.HasPrefix(other, prefix) {
			count++
		}
	}
	if count >= hostAskedPerConnection {
		return "busy"
	}
	var timer *time.Timer
	timer = time.AfterFunc(hostRequestTTL, func() {
		h.mu.Lock()
		current := h.asked[key] == timer
		if current {
			delete(h.asked, key)
		}
		h.mu.Unlock()
		if current {
			expired(connectionID, requestID)
		}
	})
	h.asked[key] = timer
	return ""
}

func (h *hostControl) forgetAsked(connectionID, requestID string) bool {
	key := hostKey(connectionID, requestID)
	h.mu.Lock()
	defer h.mu.Unlock()
	timer := h.asked[key]
	if timer == nil {
		return false
	}
	timer.Stop()
	delete(h.asked, key)
	return true
}

func (h *hostControl) give(hostConnection, requestID, requester string) bool {
	key := hostKey(hostConnection, requestID)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, taken := h.given[key]; taken {
		return false
	}
	h.given[key] = requester
	time.AfterFunc(hostRequestTTL+5*time.Second, func() {
		h.mu.Lock()
		if h.given[key] == requester {
			delete(h.given, key)
		}
		h.mu.Unlock()
	})
	return true
}

func (h *hostControl) takeGiven(hostConnection, requestID string) string {
	key := hostKey(hostConnection, requestID)
	h.mu.Lock()
	defer h.mu.Unlock()
	requester := h.given[key]
	delete(h.given, key)
	return requester
}

func (h *hostControl) openWriter(hostConnection, streamID, requester string) bool {
	key := hostKey(hostConnection, streamID)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, open := h.writers[key]; open || h.countLocked(h.writers, hostConnection) >= hostStreamsPerConnection {
		return false
	}
	h.writers[key] = requester
	return true
}

func (h *hostControl) writer(hostConnection, streamID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writers[hostKey(hostConnection, streamID)]
}

func (h *hostControl) closeWriter(hostConnection, streamID string) string {
	key := hostKey(hostConnection, streamID)
	h.mu.Lock()
	defer h.mu.Unlock()
	requester := h.writers[key]
	delete(h.writers, key)
	return requester
}

func (h *hostControl) openReader(requester, streamID, hostConnection string) bool {
	key := hostKey(requester, streamID)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, open := h.readers[key]; open || h.countLocked(h.readers, requester) >= hostStreamsPerConnection {
		return false
	}
	h.readers[key] = hostConnection
	return true
}

func (h *hostControl) reader(requester, streamID string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readers[hostKey(requester, streamID)]
}

func (h *hostControl) closeReader(requester, streamID string) string {
	key := hostKey(requester, streamID)
	h.mu.Lock()
	defer h.mu.Unlock()
	host := h.readers[key]
	delete(h.readers, key)
	return host
}

type hostLeftover struct{ other, id string }

func (h *hostControl) dropConnection(connectionID string) (given, writers, readers []hostLeftover) {
	prefix := connectionID + "\x00"
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, timer := range h.asked {
		if strings.HasPrefix(key, prefix) {
			timer.Stop()
			delete(h.asked, key)
		}
	}
	take := func(entries map[string]string) []hostLeftover {
		out := []hostLeftover{}
		for key, other := range entries {
			if id, found := strings.CutPrefix(key, prefix); found {
				out = append(out, hostLeftover{other: other, id: id})
				delete(entries, key)
			}
		}
		return out
	}
	given, writers, readers = take(h.given), take(h.writers), take(h.readers)
	delete(h.flows, connectionID)
	return given, writers, readers
}
