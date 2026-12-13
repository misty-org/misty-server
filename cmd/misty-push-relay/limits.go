package main

import (
	"math"
	"sync"
	"time"
)

type rate struct {
	perSecond float64
	burst     float64
}

var (
	originPushRate   = rate{perSecond: 20, burst: 600}
	targetPushRate   = rate{perSecond: 1.0 / 6, burst: 30}
	originTargetRate = rate{perSecond: 5, burst: 200}
	originEnrollRate = rate{perSecond: 1.0 / 60, burst: 2}
	anyEnrollRate    = rate{perSecond: 1, burst: 20}
	originRelinkRate = rate{perSecond: 1.0 / 600, burst: 1}
)

const (
	maxBuckets = 200000
	maxNonces  = 1000000
)

type bucket struct {
	tokens float64
	at     time.Time
	rate   rate
}

type limiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
}

func newLimiter() *limiter { return &limiter{buckets: map[string]*bucket{}} }

func (l *limiter) allow(key string, r rate, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxBuckets {
			l.pruneLocked(now)
		}
		b = &bucket{tokens: r.burst, at: now, rate: r}
		l.buckets[key] = b
	}
	b.tokens = min(r.burst, b.tokens+now.Sub(b.at).Seconds()*r.perSecond)
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration(math.Ceil((1-b.tokens)/r.perSecond)) * time.Second
	return false, max(wait, time.Second)
}

func (l *limiter) pruneLocked(now time.Time) {
	for key, b := range l.buckets {
		if b.tokens+now.Sub(b.at).Seconds()*b.rate.perSecond >= b.rate.burst {
			delete(l.buckets, key)
		}
	}
}

type nonceBook struct {
	mu     sync.Mutex
	seen   map[string]time.Time
	window time.Duration
}

func newNonceBook(window time.Duration) *nonceBook {
	return &nonceBook{seen: map[string]time.Time{}, window: window}
}

func (n *nonceBook) first(key string, signedAt, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.seen) >= maxNonces || len(n.seen)%4096 == 4095 {
		for seen, until := range n.seen {
			if now.After(until) {
				delete(n.seen, seen)
			}
		}
	}
	if until, ok := n.seen[key]; ok && !now.After(until) {
		return false
	}
	if len(n.seen) >= maxNonces {
		return false
	}
	n.seen[key] = signedAt.Add(n.window)
	return true
}
