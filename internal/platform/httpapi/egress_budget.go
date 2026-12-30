package api

import (
	"net/http"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/shared"
)

const egressWindow = 24 * time.Hour

type EgressBudget struct {
	PerIdentityDailyBytes int64
	GlobalDailyBytes      int64
}

func DefaultEgressBudget() EgressBudget {
	return EgressBudget{
		PerIdentityDailyBytes: 25 << 30,
		GlobalDailyBytes:      200 << 30,
	}
}

type egressRecord struct {
	bytes     int64
	windowEnd time.Time
}

type EgressGuard struct {
	Mu       sync.Mutex
	Now      func() time.Time
	budget   EgressBudget
	PerKey   map[string]*egressRecord
	global   egressRecord
	MaxKeys  int
	refusals int64
}

func NewEgressGuard(budget EgressBudget) *EgressGuard {
	if budget.PerIdentityDailyBytes <= 0 || budget.GlobalDailyBytes <= 0 {
		budget = DefaultEgressBudget()
	}
	return &EgressGuard{
		Now:     time.Now,
		budget:  budget,
		PerKey:  make(map[string]*egressRecord),
		MaxKeys: defaultLimiterMaxKeys,
	}
}

// Allow counts a download against its person's budget and the server's, on this copy and then on all of them.
func (g *EgressGuard) Allow(key string, size int64) bool {
	size = max(size, 0)
	return g.allowHere(key, size) &&
		shared.Add("egress", size, egressWindow) < g.budget.GlobalDailyBytes+size &&
		shared.Add("egress:"+key, size, egressWindow) < g.budget.PerIdentityDailyBytes+size
}

func (g *EgressGuard) allowHere(key string, size int64) bool {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	now := g.Now()

	if g.global.windowEnd.Before(now) {
		g.global = egressRecord{windowEnd: now.Add(egressWindow)}
	}
	if g.global.bytes >= g.budget.GlobalDailyBytes {
		g.refusals++
		return false
	}

	record := g.PerKey[key]
	if record == nil || record.windowEnd.Before(now) {
		if record == nil {
			if len(g.PerKey) >= g.MaxKeys {
				g.purgeLocked(now)
			}
			if len(g.PerKey) >= g.MaxKeys {
				g.global.bytes += size
				return true
			}
		}
		record = &egressRecord{windowEnd: now.Add(egressWindow)}
		g.PerKey[key] = record
	}
	if record.bytes >= g.budget.PerIdentityDailyBytes {
		g.refusals++
		return false
	}

	record.bytes += size
	g.global.bytes += size
	return true
}

func (g *EgressGuard) purgeLocked(now time.Time) {
	for key, record := range g.PerKey {
		if record.windowEnd.Before(now) {
			delete(g.PerKey, key)
		}
	}
}

func WriteQuotaExceeded(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "3600")
	writeJSON(w, http.StatusTooManyRequests, map[string]string{
		"code":    "egress_quota_exceeded",
		"message": "Download limit reached for today. Try again later.",
	})
}
