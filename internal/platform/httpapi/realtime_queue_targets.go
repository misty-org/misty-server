package api

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *RealtimeService) announceQueueTargets(userID, deviceID string) {
	if s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.database.AnnounceTargetedQueueHeads(ctx, userID, deviceID, s); err != nil {
		log.Printf("announcing the messages waiting for device %s: %v", deviceID, err)
	}
}

func (s *RealtimeService) MainDeviceChanged(userID, deviceID string) {
	if s == nil {
		return
	}
	if err := s.routeHost(hostRoute{Kind: hostRouteMain, User: userID, Device: deviceID}); err != nil {
		log.Printf("telling %s's devices about the main computer: %v", userID, err)
	}
}

func (s *RealtimeService) deliverMain(route hostRoute) {
	if route.User == "" || !db.ValidDeviceID(route.Device) {
		return
	}
	out, err := json.Marshal(map[string]any{"type": "device.main", "device_id": route.Device})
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
