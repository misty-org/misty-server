package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/collab"
	"github.com/misty-org/misty-server/internal/collab/admit"
	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	collabWriteWait   = 10 * time.Second
	collabPongWait    = 90 * time.Second
	collabPingPeriod  = 30 * time.Second
	collabCloseWait   = 5 * time.Second
	collabSendBacklog = 1024
)

var (
	errCollabBacklog   = errors.New("collab: the connection is not keeping up")
	errCollabProxyLoop = errors.New("collab: internal proxy loop prevented")
)

var collabUpgrader = websocket.Upgrader{
	ReadBufferSize:  16 * 1024,
	WriteBufferSize: 16 * 1024,
	CheckOrigin:     func(_ *http.Request) bool { return true },
}

func newCollabConnID() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	return "cn_" + hex.EncodeToString(raw)
}

type collabOutbound struct {
	frame  wire.Frame
	close  bool
	code   int
	reason string
}

type collabSocket struct {
	id             string
	out            chan collabOutbound
	once           sync.Once
	closed         chan struct{}
	selfURL        string
	proxyInternal  bool
	hopped         bool
	forwardHeaders http.Header
	rawQuery       string
}

func collabProxyHeaders(r *http.Request) http.Header {
	headers := http.Header{}
	for _, key := range []string{"Authorization", security.DPoPHeader, "Cookie"} {
		if value := r.Header.Get(key); value != "" {
			headers.Set(key, value)
		}
	}
	if forwardedHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); forwardedHost != "" {
		headers.Set("X-Forwarded-Host", forwardedHost)
	} else if r.Host != "" {
		headers.Set("X-Forwarded-Host", r.Host)
	}
	if forwardedProto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwardedProto != "" {
		headers.Set("X-Forwarded-Proto", forwardedProto)
	} else if r.TLS != nil {
		headers.Set("X-Forwarded-Proto", "https")
	} else {
		headers.Set("X-Forwarded-Proto", "http")
	}
	headers.Set(InternalHopHeader, "1")
	return headers
}

type collabUpstreamProxy struct {
	ws   *websocket.Conn
	out  chan wire.Frame
	done chan struct{}
	once sync.Once
}

func (p *collabUpstreamProxy) Send(frame wire.Frame) error {
	select {
	case <-p.done:
		return errCollabBacklog
	default:
	}
	select {
	case p.out <- frame:
		return nil
	default:
		p.Close()
		return errCollabBacklog
	}
}

func (p *collabUpstreamProxy) Close() {
	p.once.Do(func() {
		close(p.done)
		_ = p.ws.Close()
	})
}

func (p *collabUpstreamProxy) writeLoop() {
	ping := time.NewTicker(collabPingPeriod)
	defer ping.Stop()
	defer p.Close()
	for {
		select {
		case frame := <-p.out:
			_ = p.ws.SetWriteDeadline(time.Now().Add(collabWriteWait))
			kind := websocket.BinaryMessage
			if frame.Text {
				kind = websocket.TextMessage
			}
			if err := p.ws.WriteMessage(kind, frame.Data); err != nil {
				return
			}
		case <-ping.C:
			if err := p.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(collabWriteWait)); err != nil {
				return
			}
		case <-p.done:
			return
		}
	}
}

func (p *collabUpstreamProxy) readLoop(downstream *collabSocket) {
	defer p.Close()
	p.ws.SetReadLimit(wire.MaxFrameBytes + 1024)
	_ = p.ws.SetReadDeadline(time.Now().Add(collabPongWait))
	p.ws.SetPongHandler(func(string) error { return p.ws.SetReadDeadline(time.Now().Add(collabPongWait)) })
	for {
		kind, data, err := p.ws.ReadMessage()
		if err != nil {
			var closeErr *websocket.CloseError
			if errors.As(err, &closeErr) {
				downstream.Close(closeErr.Code, closeErr.Text)
				return
			}
			downstream.Close(wire.CloseInternal, "upstream_closed")
			return
		}
		if kind != websocket.TextMessage && kind != websocket.BinaryMessage {
			continue
		}
		if err := downstream.Send(wire.Frame{Text: kind == websocket.TextMessage, Data: data}); err != nil {
			return
		}
	}
}

func (c *collabSocket) StartProxy(ownerURL string, openFrame wire.Frame) (collab.Proxy, bool, error) {
	if !c.proxyInternal || ownerURL == "" || ownerURL == c.selfURL {
		return nil, false, nil
	}
	target, err := ParseInternalURL(ownerURL)
	if err != nil || target == nil {
		return nil, false, nil
	}
	if c.hopped {
		return nil, true, errCollabProxyLoop
	}
	wsScheme := "ws"
	if target.Scheme == "https" {
		wsScheme = "wss"
	}
	upstreamURL := wsScheme + "://" + target.Host + "/v1/collab"
	if c.rawQuery != "" {
		upstreamURL += "?" + c.rawQuery
	}
	dialer := websocket.Dialer{
		NetDialContext:   internalDialContext,
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   16 * 1024,
		WriteBufferSize:  16 * 1024,
	}
	upstream, resp, err := dialer.Dial(upstreamURL, c.forwardHeaders)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, true, err
	}
	_ = upstream.SetWriteDeadline(time.Now().Add(collabWriteWait))
	if err := upstream.WriteMessage(websocket.TextMessage, openFrame.Data); err != nil {
		_ = upstream.Close()
		return nil, true, err
	}
	proxy := &collabUpstreamProxy{
		ws:   upstream,
		out:  make(chan wire.Frame, collabSendBacklog),
		done: make(chan struct{}),
	}
	go proxy.writeLoop()
	go proxy.readLoop(c)
	return proxy, true, nil
}

func (c *collabSocket) ID() string { return c.id }

func (c *collabSocket) Send(frame wire.Frame) error {
	select {
	case <-c.closed:
		return nil
	default:
	}
	select {
	case c.out <- collabOutbound{frame: frame}:
		return nil
	default:
		c.Close(wire.CloseInternal, "slow")
		return errCollabBacklog
	}
}

func (c *collabSocket) Close(code int, reason string) {
	c.once.Do(func() {
		close(c.closed)
		select {
		case c.out <- collabOutbound{close: true, code: code, reason: reason}:
		default:
		}
	})
}

func bearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) > 7 && strings.EqualFold(header[:7], "bearer ") {
		return strings.TrimSpace(header[7:])
	}
	return ""
}

func collabCredential(r *http.Request) (admit.Credential, error) {
	if _, scheme, ok := accounts.AuthorizationToken(r); ok && scheme == security.DPoPScheme {
		claims, err := accounts.VerifiedSession(r)
		if err != nil {
			return admit.Credential{}, err
		}
		return admit.PersonCredential(admit.PersonToken{UserID: claims.Subject, SessionID: security.SessionPublicID(claims.SessionID)}), nil
	}
	if len(r.Header.Values(security.DPoPHeader)) == 0 {
		return admit.TokenCredential(bearerToken(r)), nil
	}
	proof, err := accounts.RequestProof(r)
	if err != nil {
		return admit.Credential{}, err
	}
	return admit.ProvenTokenCredential(bearerToken(r), proof.JKT), nil
}

func refuseCollabCredential(w http.ResponseWriter, err error) {
	if security.DPoPErrorCode(err) != "" {
		writeProofRefused(w, err)
		return
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
}

func (t *CollabTransports) Socket() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !websocket.IsWebSocketUpgrade(r) {
			w.Header().Set("Upgrade", "websocket")
			writeJSON(w, http.StatusUpgradeRequired, map[string]string{"code": "websocket_upgrade_required"})
			return
		}
		credential, err := collabCredential(r)
		if err != nil {
			refuseCollabCredential(w, err)
			return
		}
		ws, err := collabUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		conn := &collabSocket{
			id:             newCollabConnID(),
			out:            make(chan collabOutbound, collabSendBacklog),
			closed:         make(chan struct{}),
			selfURL:        t.SelfURL,
			proxyInternal:  t.ProxyInternal,
			hopped:         r.Header.Get(InternalHopHeader) != "",
			forwardHeaders: collabProxyHeaders(r),
			rawQuery:       r.URL.RawQuery,
		}
		session := t.Rooms.Open(conn, credential)
		done := make(chan struct{})
		read := make(chan struct{})
		go collabSocketWriter(ws, conn, done, read)
		ws.SetReadLimit(wire.MaxFrameBytes + 1024)
		_ = ws.SetReadDeadline(time.Now().Add(collabPongWait))
		ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(collabPongWait)) })
		for {
			kind, data, err := ws.ReadMessage()
			if err != nil {
				var closeErr *websocket.CloseError
				if errors.As(err, &closeErr) || errors.Is(err, websocket.ErrReadLimit) {
					if errors.Is(err, websocket.ErrReadLimit) {
						conn.Close(wire.CloseTooLarge, "too_large")
					}
				}
				break
			}
			if kind != websocket.TextMessage && kind != websocket.BinaryMessage {
				continue
			}
			session.Receive(wire.Frame{Text: kind == websocket.TextMessage, Data: data})
		}
		close(read)
		session.Closed()
		conn.Close(wire.CloseNormal, "normal")
		<-done
	}
}

func collabSocketClosing(ws *websocket.Conn, code int, reason string, read <-chan struct{}) {
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(collabWriteWait))
	wait := time.NewTimer(collabCloseWait)
	defer wait.Stop()
	select {
	case <-read:
	case <-wait.C:
	}
}

func collabSocketWriter(ws *websocket.Conn, conn *collabSocket, done chan struct{}, read <-chan struct{}) {
	defer close(done)
	defer ws.Close()
	ping := time.NewTicker(collabPingPeriod)
	defer ping.Stop()
	for {
		select {
		case message := <-conn.out:
			_ = ws.SetWriteDeadline(time.Now().Add(collabWriteWait))
			if message.close {
				collabSocketClosing(ws, message.code, message.reason, read)
				return
			}
			kind := websocket.BinaryMessage
			if message.frame.Text {
				kind = websocket.TextMessage
			}
			if err := ws.WriteMessage(kind, message.frame.Data); err != nil {
				conn.Close(wire.CloseInternal, "internal")
				return
			}
		case <-conn.closed:
			for {
				select {
				case message := <-conn.out:
					if message.close {
						collabSocketClosing(ws, message.code, message.reason, read)
						return
					}
					kind := websocket.BinaryMessage
					if message.frame.Text {
						kind = websocket.TextMessage
					}
					_ = ws.SetWriteDeadline(time.Now().Add(collabWriteWait))
					if ws.WriteMessage(kind, message.frame.Data) != nil {
						return
					}
				default:
					return
				}
			}
		case <-ping.C:
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(collabWriteWait)); err != nil {
				conn.Close(wire.CloseInternal, "internal")
				return
			}
		}
	}
}

type CollabTransports struct {
	Rooms         *collab.Rooms
	SelfURL       string
	ProxyInternal bool
}
