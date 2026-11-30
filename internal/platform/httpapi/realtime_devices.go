package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxDeviceAddrs = 32

type onlineDevice struct {
	ID         string
	Name       string
	Platform   string
	EndpointID string
	Addrs      []string
}

type DevicePeer struct {
	db.AccountDevice
	Online bool     `json:"online"`
	Addrs  []string `json:"addrs"`
}

func (s *RealtimeService) SetIrohRelayURL(address string) { s.irohRelayURL = address }

func (s *RealtimeService) IrohRelayURL() string {
	if s == nil {
		return ""
	}
	return s.irohRelayURL
}

func cleanDeviceAddrs(raw []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, value := range raw {
		if len(out) >= maxDeviceAddrs {
			break
		}
		addr, err := netip.ParseAddrPort(strings.TrimSpace(value))
		if err != nil || addr.Port() == 0 {
			continue
		}
		ip := addr.Addr()
		if ip.Zone() != "" || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalMulticast() {
			continue
		}
		text := netip.AddrPortFrom(ip.Unmap(), addr.Port()).String()
		if !seen[text] {
			seen[text] = true
			out = append(out, text)
		}
	}
	sort.Strings(out)
	return out
}

func (s *RealtimeService) helloDevice(client *RealtimeClient, payload []byte) {
	var hello struct {
		DeviceID   string   `json:"device_id"`
		Name       string   `json:"name"`
		Platform   string   `json:"platform"`
		EndpointID string   `json:"endpoint_id"`
		Addrs      []string `json:"addrs"`
	}
	if json.Unmarshal(payload, &hello) != nil || s.database == nil {
		return
	}
	device := onlineDevice{
		ID:         strings.ToLower(strings.TrimSpace(hello.DeviceID)),
		Name:       strings.TrimSpace(hello.Name),
		Platform:   strings.ToLower(strings.TrimSpace(hello.Platform)),
		EndpointID: strings.ToLower(strings.TrimSpace(hello.EndpointID)),
		Addrs:      cleanDeviceAddrs(hello.Addrs),
	}
	s.Mu.RLock()
	current := client.device
	s.Mu.RUnlock()
	sameDevice := current != nil && current.ID == device.ID && current.Name == device.Name &&
		current.Platform == device.Platform && current.EndpointID == device.EndpointID
	if sameDevice && slices.Equal(current.Addrs, device.Addrs) {
		return
	}
	if !sameDevice {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := s.database.HelloAccountDevice(ctx, client.UserID, client.SessionID, db.AccountDevice{
			ID: device.ID, Name: device.Name, Platform: device.Platform, EndpointID: device.EndpointID,
		})
		cancel()
		if err != nil {
			s.refuseDevice(client, device.ID, err)
			return
		}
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
	go s.PublishDevicePeers(client.UserID)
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
	online := map[string]map[string]bool{}
	s.Mu.RLock()
	for client := range s.clientsByUser[userID] {
		device := client.device
		if device == nil {
			continue
		}
		key := device.ID + "\x00" + device.EndpointID
		if online[key] == nil {
			online[key] = map[string]bool{}
		}
		for _, addr := range device.Addrs {
			online[key][addr] = true
		}
	}
	s.Mu.RUnlock()
	peers := make([]DevicePeer, 0, len(devices))
	for _, device := range devices {
		peer := DevicePeer{AccountDevice: device, Addrs: []string{}}
		if addrs, ok := online[device.ID+"\x00"+device.EndpointID]; ok {
			peer.Online = true
			for addr := range addrs {
				peer.Addrs = append(peer.Addrs, addr)
			}
			sort.Strings(peer.Addrs)
		}
		peers = append(peers, peer)
	}
	return peers, nil
}

func (s *RealtimeService) PublishDevicePeers(userID string) {
	if s == nil || s.database == nil {
		return
	}
	s.devicePeersMu.Lock()
	defer s.devicePeersMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	peers, err := s.DevicePeers(ctx, userID)
	if err != nil {
		log.Printf("Realtime device peers for user %s: %v", userID, err)
		return
	}
	payload, err := json.Marshal(map[string]any{"type": "device.peers", "devices": peers})
	if err != nil {
		return
	}
	s.SendToUsers([]string{userID}, payload)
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
	s.PublishDevicePeers(userID)
}
