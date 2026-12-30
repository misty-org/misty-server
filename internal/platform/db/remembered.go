package db

import (
	"sync"
	"time"
)

const (
	rememberedFor  = time.Minute
	rememberedMost = 100_000
)

// remembered holds answers that stay true, for a minute, so that one slow or lost signal can't keep one for longer.
type remembered struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func (r *remembered) has(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.until[key])
}

func (r *remembered) add(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.until == nil || len(r.until) >= rememberedMost {
		r.until = map[string]time.Time{}
	}
	r.until[key] = time.Now().Add(rememberedFor)
}
