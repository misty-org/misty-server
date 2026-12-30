// Package shared holds what copies of the server must know of each other from one moment to the next: how often someone
// asked, which one-time proofs were used, and messages for a connection on another copy. It lives in Redis. A server that
// runs as one copy has none and keeps all of this in its own memory. Nothing here is ever the only record of anything.
package shared

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// patience is how long a request waits for Redis. After that the copy goes by its own memory.
const patience = 100 * time.Millisecond

var client atomic.Pointer[redis.Client]
var lastComplaint atomic.Int64

// Open connects this copy to the others. Without an address it stays on its own.
func Open(ctx context.Context, address string) error {
	if address == "" {
		return nil
	}
	options, err := redis.ParseURL(address)
	if err != nil {
		return fmt.Errorf("MISTY_REDIS_URL is not a Redis address: %w", err)
	}
	opened := redis.NewClient(options)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := opened.Ping(ctx).Err(); err != nil {
		_ = opened.Close()
		return fmt.Errorf("reach Redis: %w", err)
	}
	client.Store(opened)
	return nil
}

func Close() {
	if opened := client.Swap(nil); opened != nil {
		_ = opened.Close()
	}
}

func On() bool { return client.Load() != nil }

func complain(what string, err error) {
	now := time.Now().Unix()
	if last := lastComplaint.Load(); now-last >= 10 && lastComplaint.CompareAndSwap(last, now) {
		log.Printf("Redis (%s): %v", what, err)
	}
}

// take counts in two windows, this one and the last, and weighs the last by how much of it still counts.
var take = redis.NewScript(`
local limit, window = tonumber(ARGV[1]), tonumber(ARGV[2])
local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
local slot = math.floor(now / window)
local held = redis.call('HMGET', KEYS[1], 's', 'n', 'p')
local at, count, before = tonumber(held[1] or slot), tonumber(held[2] or 0), tonumber(held[3] or 0)
if at == slot - 1 then before, count = count, 0 elseif at ~= slot then before, count = 0, 0 end
local passed = now - slot * window
if count + before * (window - passed) / window >= limit then return window - passed end
redis.call('HSET', KEYS[1], 's', slot, 'n', count + 1, 'p', before)
redis.call('PEXPIRE', KEYS[1], window * 2)
return -1`)

// Take uses one of the times a key may ask in a window. Without Redis it always lets through: the copy's own count decides.
func Take(key string, limit int, window time.Duration) (bool, time.Duration) {
	opened := client.Load()
	if opened == nil {
		return true, 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	wait, err := take.Run(ctx, opened, []string{"misty:limit:" + key}, limit, window.Milliseconds()).Int64()
	if err != nil {
		complain("limits", err)
		return true, 0
	}
	if wait < 0 {
		return true, 0
	}
	return false, time.Duration(wait) * time.Millisecond
}

// First holds for the first copy that says a key within its lifetime, so a one-time proof counts once on all of them.
func First(key string, lifetime time.Duration) bool {
	opened := client.Load()
	if opened == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	_, err := opened.SetArgs(ctx, "misty:once:"+key, 1, redis.SetArgs{Mode: "NX", TTL: lifetime}).Result()
	if err == redis.Nil {
		return false
	}
	if err != nil {
		complain("one-time proofs", err)
	}
	return true
}

var add = redis.NewScript(`
local total = redis.call('INCRBY', KEYS[1], ARGV[1])
if redis.call('PTTL', KEYS[1]) < 0 then redis.call('PEXPIRE', KEYS[1], ARGV[2]) end
return total`)

// Add adds to a total that starts again after its window, and gives the total of all copies. It is 0 without Redis.
func Add(key string, amount int64, window time.Duration) int64 {
	opened := client.Load()
	if opened == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	total, err := add.Run(ctx, opened, []string{"misty:total:" + key}, amount, window.Milliseconds()).Int64()
	if err != nil {
		complain("totals", err)
		return 0
	}
	return total
}

// Publish tells every copy that listens. What matters after a restart belongs in the database instead.
func Publish(ctx context.Context, channel string, payload []byte) error {
	opened := client.Load()
	if opened == nil {
		return fmt.Errorf("no Redis to tell the other copies through")
	}
	return opened.Publish(ctx, "misty:"+channel, payload).Err()
}

// Listen hears what every copy publishes, this one included, until stopped. It reconnects by itself.
func Listen(ctx context.Context, channel string, hear func([]byte)) error {
	opened := client.Load()
	if opened == nil {
		return nil
	}
	heard := opened.Subscribe(ctx, "misty:"+channel)
	if _, err := heard.Receive(ctx); err != nil {
		_ = heard.Close()
		return fmt.Errorf("listen on Redis: %w", err)
	}
	go func() {
		defer func() { _ = heard.Close() }()
		messages := heard.Channel(redis.WithChannelSize(4096))
		for {
			select {
			case <-ctx.Done():
				return
			case message, open := <-messages:
				if !open {
					return
				}
				hear([]byte(message.Payload))
			}
		}
	}()
	return nil
}
