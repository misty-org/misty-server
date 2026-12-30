package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const deadPresenceSweep = 30 * time.Second

func newRealtimeInstanceID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func (s *RealtimeService) newConnectionID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return s.instanceID + "." + hex.EncodeToString(raw)
}

func (s *RealtimeService) holdInstance() error {
	if s.database == nil || s.database.Conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := s.database.OwnConnection(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext($1))`, db.RealtimeInstanceLock(s.instanceID)); err != nil {
		_ = conn.Close()
		return err
	}
	s.instanceLock = conn
	go s.clearDeadPresence()
	return nil
}

func (s *RealtimeService) appConnectedLocked(userID string) bool {
	for client := range s.clientsByUser[userID] {
		if !client.host {
			return true
		}
	}
	return false
}

func (s *RealtimeService) sweepDeadPresence() {
	if s.database == nil {
		return
	}
	ticker := time.NewTicker(deadPresenceSweep)
	defer ticker.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-ticker.C:
			s.clearDeadPresence()
		}
	}
}
