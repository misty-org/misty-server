package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	realtimeWriteWait  = 10 * time.Second
	realtimePongWait   = 90 * time.Second
	realtimePingPeriod = 30 * time.Second
)

type RealtimeClient struct {
	sessionClient  string
	UserID         string
	SessionID      string
	ConnectionID   string
	conn           *websocket.Conn
	Send           chan []byte
	Done           chan struct{}
	once           sync.Once
	viewingSpaceID string
	active         bool
	place          string
	itemID         string
	placeAt        time.Time
	lastTypingAt   time.Time
	typingScopes   map[string]bool
	turnStateAt    time.Time
	turnStateCount int
	idle           bool
	voiceSpaceID   string
	voiceChannelID string
	voiceWindowAt  time.Time
	voiceFrames    int
	eventPrefix    string
	device         *onlineDevice
	host           bool
	DeviceID       string
	jkt            string
	presenceRole   string
	presence       bool
	// asker marks one HTTP request that asks a computer for something. Only its connection ID leads to it.
	asker bool
}

type RealtimeService struct {
	database      *db.Database
	dsn           string
	listener      *pq.Listener
	Mu            sync.RWMutex
	clients       map[*RealtimeClient]struct{}
	clientsByUser map[string]map[*RealtimeClient]struct{}
	Viewers       map[string]map[*RealtimeClient]struct{}
	lastStatus    map[string]string
	closed        chan struct{}
	closeOnce     sync.Once
	instanceID    string
	instanceLock  *sql.Conn
	connections   map[string]*RealtimeClient
	hosts         *hostControl
	askers        map[string]int
	stopping      chan struct{}
	stopOnce      sync.Once
	transfers     *fileTransfers
	remoteVoice   map[string]map[string]map[string][]string
	fanoutMu      sync.Mutex
	fanoutQueue   [][]byte
	fanoutRunning bool
	fanoutClosed  bool
	fanoutCtx     context.Context
	fanoutCancel  context.CancelFunc
	fanoutWG      sync.WaitGroup
	notifyControl func(context.Context, []byte) error
	internalURL   string
}

func NewRealtimeService(database *db.Database, dsn string) *RealtimeService {
	var notifyControl func(context.Context, []byte) error
	if database != nil {
		notifyControl = database.NotifySpaceControl
	}
	fanoutCtx, fanoutCancel := context.WithCancel(context.Background())
	transfers := newFileTransfers()
	svc := &RealtimeService{
		database:      database,
		dsn:           dsn,
		clients:       map[*RealtimeClient]struct{}{},
		clientsByUser: map[string]map[*RealtimeClient]struct{}{},
		Viewers:       map[string]map[*RealtimeClient]struct{}{},
		lastStatus:    map[string]string{},
		closed:        make(chan struct{}),
		instanceID:    newRealtimeInstanceID(),
		connections:   map[string]*RealtimeClient{},
		hosts:         newHostControl(database),
		askers:        map[string]int{},
		stopping:      make(chan struct{}),
		transfers:     transfers,
		remoteVoice:   map[string]map[string]map[string][]string{},
		fanoutCtx:     fanoutCtx,
		fanoutCancel:  fanoutCancel,
		notifyControl: notifyControl,
	}
	if database != nil {
		transfers.onRemove = func(transferID string) {
			if svc.InternalURL() == "" {
				return
			}
			svc.fanoutMu.Lock()
			if svc.fanoutClosed {
				svc.fanoutMu.Unlock()
				return
			}
			svc.fanoutWG.Add(1)
			svc.fanoutMu.Unlock()
			go func() {
				defer svc.fanoutWG.Done()
				ctx, cancel := context.WithTimeout(svc.fanoutCtx, 3*time.Second)
				defer cancel()
				_ = database.DeleteFileTransferRoute(ctx, transferID)
			}()
		}
	}
	return svc
}

func (s *RealtimeService) Start() error {
	if s.dsn == "" {
		return errors.New("database DSN is required for realtime")
	}
	s.listener = pq.NewListener(s.dsn, time.Second, 30*time.Second, nil)
	if err := s.listener.Listen("misty_space_events"); err != nil {
		return err
	}
	if err := s.listener.Listen("misty_space_control"); err != nil {
		return err
	}
	if err := s.listener.Listen(db.HostControlChannel); err != nil {
		return err
	}
	if err := s.listener.Ping(); err != nil {
		return err
	}
	if err := s.holdInstance(); err != nil {
		return err
	}
	go s.listen()
	go s.sweepDeadPresence()
	return nil
}

// StopWaiting answers every request that waits for a device, so that the server can stop without waiting for them.
func (s *RealtimeService) StopWaiting() {
	s.stopOnce.Do(func() {
		close(s.stopping)
		s.transfers.stopAll()
	})
}

func (s *RealtimeService) Close() error {
	s.StopWaiting()
	var err error
	s.closeOnce.Do(func() {
		s.fanoutMu.Lock()
		s.fanoutClosed = true
		s.fanoutQueue = nil
		s.fanoutMu.Unlock()
		if s.fanoutCancel != nil {
			s.fanoutCancel()
		}
		close(s.closed)
		s.fanoutWG.Wait()
		if s.listener != nil {
			err = s.listener.Close()
		}
		if s.instanceLock != nil {
			_ = s.instanceLock.Close()
		}
		s.Mu.Lock()
		for client := range s.clients {
			if client.conn != nil {
				_ = client.conn.Close()
			}
		}
		s.clients = map[*RealtimeClient]struct{}{}
		s.clientsByUser = map[string]map[*RealtimeClient]struct{}{}
		s.Viewers = map[string]map[*RealtimeClient]struct{}{}
		s.connections = map[string]*RealtimeClient{}
		s.Mu.Unlock()
	})
	return err
}

func (s *RealtimeService) Health() error {
	if s == nil || s.listener == nil {
		return errors.New("realtime listener is not started")
	}
	return s.listener.Ping()
}

func (s *RealtimeService) listen() {
	for {
		select {
		case <-s.closed:
			return
		case notification, ok := <-s.listener.Notify:
			if !ok {
				return
			}
			if notification == nil {
				s.broadcastReset()
				continue
			}
			if notification.Channel == "misty_space_control" {
				s.broadcastControl([]byte(notification.Extra))
			} else if notification.Channel == db.HostControlChannel {
				s.receiveHostNotification([]byte(notification.Extra))
			} else {
				eventID, err := strconv.ParseInt(notification.Extra, 10, 64)
				if err == nil {
					s.BroadcastEvent(eventID)
				}
			}
		case <-time.After(45 * time.Second):
			go s.listener.Ping()
		}
	}
}

func (s *RealtimeService) broadcastControl(payload []byte) {
	if s.handleFanout(payload) {
		return
	}
	var control struct {
		Type           string   `json:"type"`
		Kind           string   `json:"kind"`
		SessionID      string   `json:"session_id"`
		SpaceID        string   `json:"space_id"`
		UserIDs        []string `json:"user_ids"`
		KeepConnection bool     `json:"keep_connection"`
	}
	if json.Unmarshal(payload, &control) != nil {
		return
	}
	if control.Kind == db.CollabSignalSessionEnded {
		s.closeSession(control.SessionID)
		return
	}
	affected := map[string]bool{}
	for _, userID := range control.UserIDs {
		affected[userID] = true
	}
	envelopeFields := map[string]any{"type": "control", "action": control.Type, "space_id": control.SpaceID}
	envelope, _ := json.Marshal(envelopeFields)
	s.Mu.RLock()
	clients := make([]*RealtimeClient, 0)
	for client := range s.clients {
		if affected[client.UserID] {
			clients = append(clients, client)
		}
	}
	s.Mu.RUnlock()
	for _, client := range clients {
		s.deliver(client, envelope)
		if control.KeepConnection {
			continue
		}
		go func(target *RealtimeClient) {
			timer := time.NewTimer(150 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-target.Done:
				return
			}
			_ = target.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "Space access changed"), time.Now().Add(time.Second))
			_ = target.conn.Close()
			s.Unregister(target)
		}(client)
	}
}

func (s *RealtimeService) closeSession(sessionID string) {
	if sessionID == "" {
		return
	}
	accounts.RevokeSession(sessionID)
	s.Mu.RLock()
	clients := make([]*RealtimeClient, 0)
	for client := range s.clients {
		if client.SessionID == sessionID {
			clients = append(clients, client)
		}
	}
	if s.askers[sessionID] > 0 {
		for _, client := range s.connections {
			if client.asker && client.SessionID == sessionID {
				client.end()
			}
		}
	}
	s.Mu.RUnlock()
	s.transfers.endSession(sessionID)
	for _, client := range clients {
		_ = client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "Signed out"), time.Now().Add(time.Second))
		_ = client.conn.Close()
		s.Unregister(client)
	}
}

func (s *RealtimeService) Ticket() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			After int64 `json:"after"`
		}
		if r.ContentLength > 0 && decodeJSON(w, r, &body) != nil {
			return
		}
		token, hash, err := randomToken()
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		claims, err := accounts.VerifiedSession(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
			return
		}
		ticket := db.RealtimeTicket{UserID: userID, SessionID: security.SessionPublicID(claims.SessionID), JKT: claims.JKT(), After: body.After}
		if err := s.database.CreateRealtimeTicket(r.Context(), ticket, hash, time.Now().UTC().Add(60*time.Second)); err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ticket": token, "expires_in": 60})
	}
}

var realtimeUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(_ *http.Request) bool { return true },
}

func randomToken() (string, string, error) {
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	return token, security.HashToken(token), nil
}
