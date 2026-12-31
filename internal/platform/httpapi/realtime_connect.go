package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const realtimeReplayLimit = 500

func (s *RealtimeService) Connect() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !websocket.IsWebSocketUpgrade(r) {
			log.Printf("Realtime WebSocket upgrade headers missing")
			w.Header().Set("Upgrade", "websocket")
			writeJSON(w, http.StatusUpgradeRequired, map[string]string{"code": "websocket_upgrade_required"})
			return
		}
		token := r.URL.Query().Get("ticket")
		if token == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_ticket"})
			return
		}
		ticket, err := s.database.ConsumeRealtimeTicket(r.Context(), security.HashToken(token))
		if err != nil {
			log.Printf("Realtime WebSocket ticket rejected: %v", err)
			writeSpaceError(w, err)
			return
		}
		userID, sessionID, after := ticket.UserID, ticket.SessionID, ticket.After
		if accounts.SessionRevoked(sessionID) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_ticket"})
			return
		}
		if len(r.Header.Values(security.DPoPHeader)) > 0 {
			proof, err := accounts.RequestProof(r)
			if err != nil || proof.JKT != ticket.JKT {
				if err == nil {
					err = &security.DPoPError{Code: security.DPoPInvalidProof, Reason: "the proof's key did not ask for this ticket"}
				}
				writeProofRefused(w, err)
				return
			}
		}
		deviceID, sessionClient, err := s.database.RealtimeSessionDevice(r.Context(), userID, sessionID)
		if errors.Is(err, db.ErrSessionNotFound) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_ticket"})
			return
		}
		if err != nil {
			log.Printf("Realtime WebSocket session device for user %s: %v", userID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		confirmed, err := s.database.RealtimeSessionConfirmed(r.Context(), userID, sessionID)
		if err != nil {
			log.Printf("Realtime WebSocket device confirmation for user %s: %v", userID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		asHost := r.URL.Query().Get("client") == "host"
		if asHost && !confirmed {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_confirmation_required"})
			return
		}
		conn, err := realtimeUpgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("Realtime WebSocket upgrade failed: %v", err)
			return
		}
		client := &RealtimeClient{sessionClient: sessionClient, UserID: userID, SessionID: sessionID, DeviceID: deviceID, jkt: ticket.JKT, conn: conn,
			Send: make(chan []byte, 256), First: make(chan []byte, 64), Done: make(chan struct{})}
		client.unconfirmed.Store(!confirmed)
		client.presenceRole = db.PresenceApp
		if sessionClient == db.SessionClientHost {
			client.presenceRole = db.PresenceHost
		}
		if only := r.URL.Query().Get("only"); only == "artifact." {
			client.eventPrefix = only
		}
		if asHost {
			client.host, client.eventPrefix = true, "host."
		}
		s.Register(client)
		s.enterPresence(client)
		events, recent, resync, newest := []db.SpaceEvent{}, []db.SpaceEvent{}, false, int64(0)
		if after >= 0 && r.URL.Query().Get("live") != "1" {
			var replay db.SpaceReplay
			replay, err = s.database.SpaceEventsReplay(r.Context(), userID, after, realtimeReplayLimit)
			if replay.Events != nil {
				events = replay.Events
			}
			if replay.Recent != nil {
				recent = replay.Recent
			}
			resync, newest = replay.Resync, replay.Newest
		}
		if err != nil {
			log.Printf("Realtime WebSocket replay failed for user %s after %d: %v", userID, after, err)
			s.Unregister(client)
			_ = conn.Close()
			return
		}
		if len(events) >= realtimeReplayLimit {
			resync = true
		}
		if !resync {
			events = append(recent, events...)
		}
		events = heardBy(client, events)
		replayMessage := map[string]any{"type": "replay", "events": events, "resync_required": resync, "connection_id": client.ConnectionID}
		if client.host {
			replayMessage["device_id"] = deviceID
		}
		if resync && newest > 0 {
			replayMessage["newest_event_id"] = newest
		}
		initial, _ := json.Marshal(replayMessage)
		if err := conn.WriteMessage(websocket.TextMessage, initial); err != nil {
			s.Unregister(client)
			_ = conn.Close()
			return
		}
		go s.writeLoop(client)
		if client.host {
			go s.followAccount(client)
		}
		s.readLoop(client)
	}
}

func (s *RealtimeService) Register(client *RealtimeClient) {
	s.Mu.Lock()
	if client.ConnectionID == "" {
		client.ConnectionID = s.newConnectionID()
	}
	s.connections[client.ConnectionID] = client
	s.clients[client] = struct{}{}
	if s.clientsByUser[client.UserID] == nil {
		s.clientsByUser[client.UserID] = map[*RealtimeClient]struct{}{}
	}
	s.clientsByUser[client.UserID][client] = struct{}{}
	s.Mu.Unlock()
	go s.PublishStatus(client.UserID)
}

func (c *RealtimeClient) end() { c.once.Do(func() { close(c.Done) }) }

func (s *RealtimeService) Unregister(client *RealtimeClient) {
	if client.asker {
		client.end()
		return
	}
	s.Mu.Lock()
	if _, ok := s.clients[client]; ok {
		delete(s.clients, client)
		delete(s.clientsByUser[client.UserID], client)
		if len(s.clientsByUser[client.UserID]) == 0 {
			delete(s.clientsByUser, client.UserID)
		}
		client.end()
	}
	if s.connections[client.ConnectionID] == client {
		delete(s.connections, client.ConnectionID)
	}
	previousSpaceID := client.viewingSpaceID
	if previousSpaceID != "" {
		s.removeViewerLocked(previousSpaceID, client)
		client.viewingSpaceID = ""
	}
	client.device = nil
	present := client.presence
	client.presence = false
	typing := make([]string, 0, len(client.typingScopes))
	for scope := range client.typingScopes {
		typing = append(typing, scope)
	}
	s.Mu.Unlock()
	if len(typing) > 0 {
		go s.clearLeftovers(client, typing)
	}
	if previousSpaceID != "" {
		s.broadcastPresence(previousSpaceID)
	}
	go s.leaveVoice(client)
	go s.hostControlGone(client, present)
	go s.PublishStatus(client.UserID)
}

func (s *RealtimeService) clearLeftovers(client *RealtimeClient, typing []string) {
	for _, scope := range typing {
		spaceID, conversationID, _ := strings.Cut(scope, "\x00")
		s.Mu.Lock()
		if s.otherClientHoldsLocked(client, func(other *RealtimeClient) bool { return other.typingScopes[scope] }) {
			s.Mu.Unlock()
			continue
		}
		if client.typingScopes == nil {
			client.typingScopes = map[string]bool{}
		}
		client.typingScopes[scope] = true
		client.lastTypingAt = time.Time{}
		s.Mu.Unlock()
		s.broadcastTyping(client, spaceID, conversationID, false)
	}
}

func (s *RealtimeService) otherClientHoldsLocked(client *RealtimeClient, holds func(*RealtimeClient) bool) bool {
	for other := range s.clientsByUser[client.UserID] {
		if other != client && holds(other) {
			return true
		}
	}
	return false
}

func (s *RealtimeService) removeViewerLocked(spaceID string, client *RealtimeClient) {
	viewers := s.Viewers[spaceID]
	if viewers == nil {
		return
	}
	delete(viewers, client)
	if len(viewers) == 0 {
		delete(s.Viewers, spaceID)
	}
}

func (s *RealtimeService) readLoop(client *RealtimeClient) {
	defer func() { s.Unregister(client); _ = client.conn.Close() }()
	client.conn.SetReadLimit(16 << 10)
	_ = client.conn.SetReadDeadline(time.Now().Add(realtimePongWait))
	client.conn.SetPongHandler(func(string) error { return client.conn.SetReadDeadline(time.Now().Add(realtimePongWait)) })
	for {
		_, payload, err := client.conn.ReadMessage()
		if err != nil {
			return
		}
		s.HandleClientMessage(client, payload)
	}
}

func (s *RealtimeService) writeLoop(client *RealtimeClient) {
	ticker := time.NewTicker(realtimePingPeriod)
	defer ticker.Stop()
	for {
		var payload []byte
		select {
		case payload = <-client.First:
		default:
		}
		if payload != nil {
			if !s.write(client, payload) {
				return
			}
			continue
		}
		select {
		case payload := <-client.First:
			if !s.write(client, payload) {
				return
			}
		case payload := <-client.Send:
			if !s.write(client, payload) {
				return
			}
		case <-ticker.C:
			_ = client.conn.SetWriteDeadline(time.Now().Add(realtimeWriteWait))
			if err := client.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case <-s.closed:
			return
		case <-client.Done:
			return
		}
	}
}

func (s *RealtimeService) write(client *RealtimeClient, payload []byte) bool {
	_ = client.conn.SetWriteDeadline(time.Now().Add(realtimeWriteWait))
	return client.conn.WriteMessage(websocket.TextMessage, payload) == nil
}

func (s *RealtimeService) ConnectionCount() int {
	if s == nil {
		return 0
	}
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	return len(s.clients)
}
