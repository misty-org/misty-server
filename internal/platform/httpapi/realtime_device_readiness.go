package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"time"
)

func (s *RealtimeService) handleDeviceReadinessMessage(client *RealtimeClient, payload []byte) bool {
	if !bytes.Contains(payload, []byte(`"device.readiness"`)) {
		return false
	}
	var frame struct {
		Type    string   `json:"type"`
		Engines []string `json:"engines"`
	}
	if json.Unmarshal(payload, &frame) != nil || frame.Type != "device.readiness" {
		return false
	}
	if s.database == nil || client.ConnectionID == "" || client.UserID == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	deviceID, changed, err := s.database.SetDeviceReadiness(ctx, client.ConnectionID, client.UserID, frame.Engines)
	if err != nil {
		log.Printf("updating device readiness for %s: %v", client.UserID, err)
		return true
	}
	if changed && deviceID != "" {
		go s.announceQueueTargets(client.UserID, deviceID)
	}
	return true
}
