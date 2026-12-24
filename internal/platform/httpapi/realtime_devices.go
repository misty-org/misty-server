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
	ID       string
	Name     string
	Platform string
}

type DevicePeer struct {
	db.AccountDevice
	Online     bool `json:"online"`
	HostOnline bool `json:"host_online"`
}

func (s *RealtimeService) helloDevice(client *RealtimeClient, payload []byte) {
	var hello struct {
		DeviceID       string          `json:"device_id"`
		Name           string          `json:"name"`
		Platform       string          `json:"platform"`
		UserPresentJKT string          `json:"user_present_jkt"`
		UserPresentJWK json.RawMessage `json:"user_present_jwk"`
		BackgroundJKT  string          `json:"background_jkt"`
		BackgroundJWK  json.RawMessage `json:"background_jwk"`
		Capabilities   json.RawMessage `json:"capabilities"`
	}
	if json.Unmarshal(payload, &hello) != nil {
		return
	}
	s.Mu.RLock()
	bound, current := client.DeviceID, client.device
	s.Mu.RUnlock()
	device := onlineDevice{
		ID:       strings.ToLower(strings.TrimSpace(hello.DeviceID)),
		Name:     strings.TrimSpace(hello.Name),
		Platform: strings.ToLower(strings.TrimSpace(hello.Platform)),
	}
	if device.ID == "" {
		device.ID = bound
	}
	if !db.ValidDeviceID(device.ID) {
		s.refuseDevice(client, device.ID, db.ErrSpaceInvalid)
		return
	}
	if bound != "" && device.ID != bound {
		s.refuseDevice(client, device.ID, db.ErrDeviceMismatch)
		return
	}
	if (current != nil && *current == device && len(hello.Capabilities) == 0 && hello.UserPresentJKT == "") || s.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err := s.database.HelloAccountDevice(ctx, client.UserID, client.SessionID, db.AccountDevice{
		ID:             device.ID,
		Name:           device.Name,
		Platform:       device.Platform,
		UserPresentJKT: hello.UserPresentJKT,
		UserPresentJWK: hello.UserPresentJWK,
		BackgroundJKT:  hello.BackgroundJKT,
		BackgroundJWK:  hello.BackgroundJWK,
		Capabilities:   hello.Capabilities,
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
	enter := client.DeviceID == ""
	if enter {
		client.DeviceID = device.ID
	}
	s.Mu.Unlock()
	if enter {
		s.enterPresence(client)
	}
}

func (s *RealtimeService) refuseDevice(client *RealtimeClient, deviceID string, err error) {
	code := "internal_error"
	switch {
	case errors.Is(err, db.ErrDeviceLimit):
		code = "device_limit_reached"
	case errors.Is(err, db.ErrSpaceInvalid):
		code = "invalid_request"
	case errors.Is(err, db.ErrDeviceMismatch):
		code = "device_mismatch"
	case errors.Is(err, db.ErrDeviceRevoked):
		code = "device_revoked"
	case errors.Is(err, db.ErrSessionNotFound):
		code = "session_ended"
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
	online, err := s.database.DevicesOnline(ctx, userID)
	if err != nil {
		return nil, err
	}
	peers := make([]DevicePeer, 0, len(devices))
	for _, device := range devices {
		state := online[device.ID]
		peers = append(peers, DevicePeer{AccountDevice: device, Online: state.App || state.Host, HostOnline: state.Host})
	}
	return peers, nil
}

func (s *RealtimeService) DeviceRemoved(userID, deviceID string) {
	if s == nil {
		return
	}
	s.applyDeviceRemoved(userID, deviceID)
	s.publishFanout(realtimeFanout{
		Type:     realtimeFanoutDeviceRemove,
		UserID:   userID,
		DeviceID: deviceID,
	})
}

func (s *RealtimeService) applyDeviceRemoved(userID, deviceID string) {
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
