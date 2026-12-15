package api

import (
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
	agentLeases    map[string]bool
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
	lastAgentsAt   time.Time
	agentStates    map[string]string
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
}

type RealtimeService struct {
	database        *db.Database
	dsn             string
	listener        *pq.Listener
	Mu              sync.RWMutex
	clients         map[*RealtimeClient]struct{}
	clientsByUser   map[string]map[*RealtimeClient]struct{}
	Viewers         map[string]map[*RealtimeClient]struct{}
	lastStatus      map[string]string
	closed          chan struct{}
	closeOnce       sync.Once
	instanceID      string
	instanceLock    *sql.Conn
	connections     map[string]*RealtimeClient
	threadReaders   map[string]threadReaders
	readersMu       sync.Mutex
	hosts           *hostControl
	coreVoiceTurns  map[string]*coreVoiceTurn
	coreVoiceJoined map[string]bool
	coreVoiceIdle   map[string]*time.Timer
}

func NewRealtimeService(database *db.Database, dsn string) *RealtimeService {
	return &RealtimeService{
		database:       database,
		dsn:            dsn,
		clients:        map[*RealtimeClient]struct{}{},
		clientsByUser:  map[string]map[*RealtimeClient]struct{}{},
		Viewers:        map[string]map[*RealtimeClient]struct{}{},
		lastStatus:     map[string]string{},
		closed:         make(chan struct{}),
		instanceID:     newRealtimeInstanceID(),
		connections:    map[string]*RealtimeClient{},
		threadReaders:  map[string]threadReaders{},
		hosts:          newHostControl(database),
		coreVoiceTurns: map[string]*coreVoiceTurn{},
	}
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
	go s.retryAgentAnswers()
	return nil
}

func (s *RealtimeService) Close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.closed)
		if s.listener != nil {
			err = s.listener.Close()
		}
		if s.instanceLock != nil {
			_ = s.instanceLock.Close()
		}
		s.Mu.Lock()
		for client := range s.clients {
			_ = client.conn.Close()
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
	var control struct {
		Destination    string          `json:"destination"`
		RelayID        string          `json:"relay_id"`
		Type           string          `json:"type"`
		Kind           string          `json:"kind"`
		SessionID      string          `json:"session_id"`
		SpaceID        string          `json:"space_id"`
		UserIDs        []string        `json:"user_ids"`
		NoteID         string          `json:"note_id"`
		KeepConnection bool            `json:"keep_connection"`
		Event          json.RawMessage `json:"event"`
	}
	if json.Unmarshal(payload, &control) != nil {
		return
	}
	if control.Kind == "agent_relay" {
		if control.Destination == s.instanceID && control.RelayID != "" {
			s.receiveAgentFrame(control.RelayID)
		}
		return
	}
	if control.Kind == "personal_agent_event" {
		if len(control.UserIDs) != 1 || len(control.Event) == 0 {
			return
		}
		payload, err := json.Marshal(map[string]any{"type": "event", "event": control.Event})
		if err != nil {
			return
		}
		s.Mu.RLock()
		var targets []*RealtimeClient
		for client := range s.clientsByUser[control.UserIDs[0]] {
			targets = append(targets, client)
		}
		s.Mu.RUnlock()
		for _, target := range targets {
			s.deliver(target, payload)
		}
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
	if control.NoteID != "" {
		envelopeFields["note_id"] = control.NoteID
	}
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
	s.Mu.RUnlock()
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
