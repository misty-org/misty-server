package security

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"io"
	"sync"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/misty-org/misty-server/internal/platform/shared"
)

const (
	dpopNoncePurpose = "misty dpop nonce v1"
	dpopNonceWindow  = 300
	dpopReplayTTL    = 10 * time.Minute
	dpopReplayShards = 64
)

type NonceSource struct {
	key []byte
}

func NewNonceSource(signingKey []byte) *NonceSource {
	key := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, signingKey, nil, []byte(dpopNoncePurpose)), key); err != nil {
		panic(err)
	}
	return &NonceSource{key: key}
}

func (n *NonceSource) forWindow(window uint64) string {
	raw := make([]byte, 8, 24)
	binary.BigEndian.PutUint64(raw, window)
	mac := hmac.New(sha256.New, n.key)
	mac.Write(raw)
	raw = append(raw, mac.Sum(nil)[:16]...)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (n *NonceSource) Current(now time.Time) string {
	return n.forWindow(uint64(now.Unix()) / dpopNonceWindow)
}

func (n *NonceSource) Valid(nonce string, now time.Time) bool {
	raw, err := base64.RawURLEncoding.DecodeString(nonce)
	if err != nil || len(raw) != 24 {
		return false
	}
	window := binary.BigEndian.Uint64(raw[:8])
	current := uint64(now.Unix()) / dpopNonceWindow
	if window != current && window+1 != current {
		return false
	}
	return hmac.Equal([]byte(n.forWindow(window)), []byte(nonce))
}

type ReplayCache struct {
	perShard int
	shards   [dpopReplayShards]replayShard
}

type replayShard struct {
	mu   sync.Mutex
	seen map[[32]byte]time.Time
}

func NewReplayCache(max int) *ReplayCache {
	per := max / dpopReplayShards
	if per < 1 {
		per = 1
	}
	cache := &ReplayCache{perShard: per}
	for index := range cache.shards {
		cache.shards[index].seen = map[[32]byte]time.Time{}
	}
	return cache
}

type replayAnswer int

const (
	replayFresh replayAnswer = iota
	replaySeen
	replayFull
)

// remember holds for a proof that no copy of the server has seen.
func (c *ReplayCache) remember(jkt, jti string, now time.Time) replayAnswer {
	key := sha256.Sum256([]byte(jkt + "\x00" + jti))
	answer := c.rememberHere(key, now)
	if answer == replayFresh && !shared.First(hex.EncodeToString(key[:]), dpopReplayTTL) {
		return replaySeen
	}
	return answer
}

func (c *ReplayCache) rememberHere(key [32]byte, now time.Time) replayAnswer {
	shard := &c.shards[key[0]%dpopReplayShards]
	shard.mu.Lock()
	defer shard.mu.Unlock()
	if until, ok := shard.seen[key]; ok && now.Before(until) {
		return replaySeen
	}
	if len(shard.seen) >= c.perShard {
		for stored, until := range shard.seen {
			if !now.Before(until) {
				delete(shard.seen, stored)
			}
		}
		if len(shard.seen) >= c.perShard {
			return replayFull
		}
	}
	shard.seen[key] = now.Add(dpopReplayTTL)
	return replayFresh
}
