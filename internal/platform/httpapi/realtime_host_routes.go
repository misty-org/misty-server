package api

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	hostRouteAsk         = "ask"
	hostRouteAnswer      = "answer"
	hostRouteUnavailable = "unavailable"
	hostRouteStream      = "stream"
	hostRouteClosed      = "closed"
	hostRouteClose       = "close"
	hostRoutePresence    = "presence"
	hostRouteMain        = "main"
	hostRouteQueue       = "queue"
	hostRoutePart        = "part"
)

func broadcastHostRoute(kind string) bool {
	return kind == hostRoutePresence || kind == hostRouteMain
}

type hostRoute struct {
	Kind          string          `json:"k"`
	To            string          `json:"to,omitempty"`
	From          string          `json:"from,omitempty"`
	ID            string          `json:"id,omitempty"`
	User          string          `json:"u,omitempty"`
	Device        string          `json:"d,omitempty"`
	Online        *bool           `json:"on,omitempty"`
	RemoteControl *bool           `json:"rc,omitempty"`
	Capabilities  json.RawMessage `json:"cap,omitempty"`
	Frame         json.RawMessage `json:"f,omitempty"`
	Part          int             `json:"p,omitempty"`
	Of            int             `json:"n,omitempty"`
	Bytes         []byte          `json:"b,omitempty"`
}

func (s *RealtimeService) routeHost(route hostRoute) error {
	payload, err := relayJSON(route)
	if err != nil {
		return err
	}
	long := len(payload) > db.HostControlLimit
	if long && (route.Kind != hostRouteAsk || len(payload) > hostPartBytes*hostPartsMost) {
		return db.ErrHostControlTooLarge
	}
	local := !broadcastHostRoute(route.Kind) && db.ConnectionInstance(route.To) == s.instanceID
	if local || s.hosts.notify == nil {
		s.receiveHostRoute(route)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if long {
		return s.routeInParts(ctx, route, payload)
	}
	return s.hosts.notify(ctx, payload)
}

func (s *RealtimeService) receiveHostNotification(payload []byte) {
	var route hostRoute
	if json.Unmarshal(payload, &route) != nil {
		return
	}
	if !broadcastHostRoute(route.Kind) && db.ConnectionInstance(route.To) != s.instanceID {
		return
	}
	if route.Kind == hostRoutePart {
		whole, ok := s.hosts.join(route)
		if !ok {
			return
		}
		route = whole
	}
	s.receiveHostRoute(route)
}

func (s *RealtimeService) localConnection(connectionID string) *RealtimeClient {
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	return s.connections[connectionID]
}

func (s *RealtimeService) receiveHostRoute(route hostRoute) {
	switch route.Kind {
	case hostRoutePresence:
		s.deliverPresence(route)
		return
	case hostRouteMain:
		s.deliverMain(route)
		return
	case hostRouteQueue:
		if host := s.localConnection(route.To); host != nil && s.isHostConnection(host) {
			s.deliver(host, route.Frame)
		}
	case hostRouteAsk:
		host := s.localConnection(route.To)
		if host == nil || !s.isHostConnection(host) {
			gone, _ := json.Marshal(map[string]any{"type": "host.unavailable", "request_id": route.ID, "reason": "gone"})
			_ = s.routeHost(hostRoute{Kind: hostRouteUnavailable, To: route.From, From: route.To, ID: route.ID, Frame: gone})
			return
		}
		if !s.hosts.give(route.To, route.ID, route.From) {
			refused, _ := json.Marshal(map[string]any{"type": "host.answer", "request_id": route.ID, "ok": false,
				"error": hostError{Code: "duplicate"}})
			_ = s.routeHost(hostRoute{Kind: hostRouteUnavailable, To: route.From, From: route.To, ID: route.ID, Frame: refused})
			return
		}
		s.deliver(host, route.Frame)
	case hostRouteAnswer:
		requester := s.localConnection(route.To)
		var answer hostFrame
		_ = json.Unmarshal(route.Frame, &answer)
		if requester == nil || !s.hosts.forgetAsked(route.To, route.ID) {
			if answer.StreamID != "" {
				_ = s.routeHost(hostRoute{Kind: hostRouteClose, To: route.From, From: route.To, ID: answer.StreamID,
					Frame: hostStreamClosed(answer.StreamID, "gone")})
			}
			return
		}
		if answer.StreamID != "" && !s.hosts.openReader(route.To, answer.StreamID, route.From) {
			_ = s.routeHost(hostRoute{Kind: hostRouteClose, To: route.From, From: route.To, ID: answer.StreamID,
				Frame: hostStreamClosed(answer.StreamID, "refused")})
			s.refuseHostRequest(requester, route.ID, "too_many_streams")
			return
		}
		s.deliver(requester, route.Frame)
	case hostRouteUnavailable:
		if requester := s.localConnection(route.To); requester != nil && s.hosts.forgetAsked(route.To, route.ID) {
			s.deliver(requester, route.Frame)
		}
	case hostRouteStream:
		requester := s.localConnection(route.To)
		if requester == nil || s.hosts.reader(route.To, route.ID) != route.From {
			_ = s.routeHost(hostRoute{Kind: hostRouteClose, To: route.From, From: route.To, ID: route.ID,
				Frame: hostStreamClosed(route.ID, "gone")})
			return
		}
		s.deliver(requester, route.Frame)
	case hostRouteClosed:
		if s.hosts.reader(route.To, route.ID) != route.From {
			return
		}
		s.hosts.closeReader(route.To, route.ID)
		if requester := s.localConnection(route.To); requester != nil {
			s.deliver(requester, route.Frame)
		}
	case hostRouteClose:
		if s.hosts.writer(route.To, route.ID) != route.From {
			return
		}
		s.hosts.closeWriter(route.To, route.ID)
		if host := s.localConnection(route.To); host != nil {
			s.deliver(host, route.Frame)
		}
	}
}

func (s *RealtimeService) deliverPresence(route hostRoute) {
	if route.User == "" || route.Online == nil || !db.ValidDeviceID(route.Device) {
		return
	}
	frame := map[string]any{"type": "device.presence", "device_id": route.Device, "online": *route.Online}
	if route.RemoteControl != nil {
		frame["remote_control"] = *route.RemoteControl
		frame["host_online"] = *route.Online
	}
	if len(route.Capabilities) > 0 && json.Valid(route.Capabilities) {
		frame["capabilities"] = route.Capabilities
	}
	out, err := json.Marshal(frame)
	if err != nil {
		return
	}
	s.Mu.RLock()
	targets := make([]*RealtimeClient, 0)
	for client := range s.clientsByUser[route.User] {
		if !client.host {
			targets = append(targets, client)
		}
	}
	s.Mu.RUnlock()
	for _, client := range targets {
		s.deliver(client, out)
	}
}

func (s *RealtimeService) enterPresence(client *RealtimeClient) {
	s.Mu.RLock()
	deviceID, role := client.DeviceID, client.presenceRole
	s.Mu.RUnlock()
	if deviceID == "" || s.database == nil {
		return
	}
	if role == "" {
		role = db.PresenceApp
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := s.database.EnterDevicePresence(ctx, client.UserID, deviceID, client.ConnectionID, role)
	if err != nil {
		log.Printf("recording the presence of device %s: %v", deviceID, err)
		return
	}
	s.Mu.Lock()
	done := false
	select {
	case <-client.Done:
		done = true
	default:
		client.presence = true
	}
	s.Mu.Unlock()
	if done {
		s.leavePresence(client.ConnectionID)
		return
	}
	if first {
		on := true
		_ = s.routeHost(hostRoute{Kind: hostRoutePresence, User: client.UserID, Device: deviceID, Online: &on})
	}
}

func (s *RealtimeService) leavePresence(connectionID string) {
	if s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	left, found, err := s.database.LeaveDevicePresence(ctx, connectionID)
	if err != nil {
		log.Printf("clearing the presence of connection %s: %v", connectionID, err)
		return
	}
	if found && left.LastHost {
		off := false
		_ = s.routeHost(hostRoute{Kind: hostRoutePresence, User: left.UserID, Device: left.DeviceID, Online: &off})

	}
}

func (s *RealtimeService) leaveStalePresence(connectionID string) {
	if s.localConnection(connectionID) == nil {
		s.leavePresence(connectionID)
	}
}

func (s *RealtimeService) clearDeadPresence() {
	if s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cleared, err := s.database.ClearDeadDevicePresence(ctx, s.instanceID)
	if err != nil {
		log.Printf("clearing the presence of stopped servers: %v", err)
		return
	}
	for _, left := range cleared {
		if left.LastHost {
			off := false
			_ = s.routeHost(hostRoute{Kind: hostRoutePresence, User: left.UserID, Device: left.DeviceID, Online: &off})
		}
	}
}

func (s *RealtimeService) hostControlGone(client *RealtimeClient, present bool) {
	given, writers, readers := s.hosts.dropConnection(client.ConnectionID)
	for _, item := range given {
		gone, _ := json.Marshal(map[string]any{"type": "host.unavailable", "request_id": item.id, "reason": "gone"})
		_ = s.routeHost(hostRoute{Kind: hostRouteUnavailable, To: item.other, From: client.ConnectionID, ID: item.id, Frame: gone})
	}
	for _, item := range writers {
		_ = s.routeHost(hostRoute{Kind: hostRouteClosed, To: item.other, From: client.ConnectionID, ID: item.id,
			Frame: hostStreamClosed(item.id, "gone")})
	}
	for _, item := range readers {
		_ = s.routeHost(hostRoute{Kind: hostRouteClose, To: item.other, From: client.ConnectionID, ID: item.id,
			Frame: hostStreamClosed(item.id, "gone")})
	}
	if present {
		s.leavePresence(client.ConnectionID)
	}
}
