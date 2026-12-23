package api

import (
	"context"
	"encoding/json"
	"time"
)

// One notification holds about 8 KB. A longer request travels to the other server in parts, which are never stored.
const (
	hostPartBytes = 5 << 10
	hostPartsMost = 4
	hostPartsKept = 30 * time.Second
)

type hostParts struct {
	since time.Time
	parts [][]byte
	left  int
}

func (s *RealtimeService) routeInParts(ctx context.Context, route hostRoute, payload []byte) error {
	count := (len(payload) + hostPartBytes - 1) / hostPartBytes
	for at := range count {
		part, err := json.Marshal(hostRoute{Kind: hostRoutePart, To: route.To, From: route.From, ID: route.ID,
			Part: at, Of: count, Bytes: payload[at*hostPartBytes : min((at+1)*hostPartBytes, len(payload))]})
		if err != nil {
			return err
		}
		if err := s.hosts.notify(ctx, part); err != nil {
			return err
		}
	}
	return nil
}

// join keeps a part, and gives back the whole route once every part of it is here. Parts can come in any order.
func (h *hostControl) join(part hostRoute) (hostRoute, bool) {
	var whole hostRoute
	if part.Of < 2 || part.Of > hostPartsMost || part.Part < 0 || part.Part >= part.Of || len(part.Bytes) == 0 {
		return whole, false
	}
	key := part.From + "\n" + part.ID
	h.mu.Lock()
	for old, waiting := range h.parts {
		if time.Since(waiting.since) > hostPartsKept {
			delete(h.parts, old)
		}
	}
	held := h.parts[key]
	if held == nil {
		held = &hostParts{since: time.Now(), parts: make([][]byte, part.Of), left: part.Of}
		h.parts[key] = held
	}
	if len(held.parts) != part.Of || held.parts[part.Part] != nil {
		h.mu.Unlock()
		return whole, false
	}
	held.parts[part.Part] = part.Bytes
	held.left--
	if held.left > 0 {
		h.mu.Unlock()
		return whole, false
	}
	delete(h.parts, key)
	h.mu.Unlock()
	var payload []byte
	for _, bytes := range held.parts {
		payload = append(payload, bytes...)
	}
	return whole, json.Unmarshal(payload, &whole) == nil && whole.Kind == hostRouteAsk && whole.To == part.To
}
