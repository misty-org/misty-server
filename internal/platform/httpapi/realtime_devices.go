package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type onlineDevice struct {
	ID         string
	Name       string
	Platform   string
	EndpointID string
}

type DevicePeer struct {
	db.AccountDevice
	Online bool `json:"online"`
}

func (s *RealtimeService) helloDevice(client *RealtimeClient, payload []byte) {
	var hello struct {
		DeviceID   string `json:"device_id"`
		Name       string `json:"name"`
		Platform   string `json:"platform"`
		EndpointID string `json:"endpoint_id"`
	}
	if json.Unmarshal(payload, &hello) != nil || s.database == nil {
		return
	}
	device := onlineDevice{
		ID:         strings.ToLower(strings.TrimSpace(hello.DeviceID)),
		Name:       strings.TrimSpace(hello.Name),
		Platform:   strings.ToLower(strings.TrimSpace(hello.Platform)),
		EndpointID: strings.ToLower(strings.TrimSpace(hello.EndpointID)),
	}
	s.Mu.RLock()
	current := client.device
	s.Mu.RUnlock()
	if current != nil && *current == device {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err := s.database.HelloAccountDevice(ctx, client.UserID, client.SessionID, db.AccountDevice{
		ID: device.ID, Name: device.Name, Platform: device.Platform, EndpointID: device.EndpointID,
	})
	cancel()
	if err != nil {
		s.refuseDevice(client, device.ID, err)
		return
	}
	s.Mu.Lock()
	select {
	case <-client.Done:
		s.Mu.Unlock()
		return
	default:
	}
	client.device = &device
	s.Mu.Unlock()
}

func (s *RealtimeService) refuseDevice(client *RealtimeClient, deviceID string, err error) {
	code := "internal_error"
	switch {
	case errors.Is(err, db.ErrDeviceLimit):
		code = "device_limit_reached"
	case errors.Is(err, db.ErrSpaceInvalid):
		code = "invalid_request"
	case errors.Is(err, db.ErrAccountNotFound):
		code = "account_not_found"
	default:
		log.Printf("Realtime device hello for user %s failed: %v", client.UserID, err)
	}
	payload, _ := json.Marshal(map[string]any{"type": "device.refused", "device_id": deviceID, "code": code})
	s.deliver(client, payload)
}

func (s *RealtimeService) DevicePeers(ctx context.Context, userID string) ([]DevicePeer, error) {
	devices, err := s.database.AccountDevices(ctx, userID)
	if err != nil {
		return nil, err
	}
	online := map[string]bool{}
	s.Mu.RLock()
	for client := range s.clientsByUser[userID] {
		if device := client.device; device != nil {
			online[device.ID+"\x00"+device.EndpointID] = true
		}
	}
	s.Mu.RUnlock()
	peers := make([]DevicePeer, 0, len(devices))
	for _, device := range devices {
		peers = append(peers, DevicePeer{AccountDevice: device, Online: online[device.ID+"\x00"+device.EndpointID]})
	}
	return peers, nil
}

func (s *RealtimeService) DeviceRemoved(userID, deviceID string) {
	if s == nil {
		return
	}
	s.Mu.Lock()
	targets := []*RealtimeClient{}
	for client := range s.clientsByUser[userID] {
		if client.device != nil && client.device.ID == deviceID {
			client.device = nil
			targets = append(targets, client)
		}
	}
	s.Mu.Unlock()
	payload, _ := json.Marshal(map[string]any{"type": "device.removed", "device_id": deviceID})
	for _, client := range targets {
		s.deliver(client, payload)
	}
}
