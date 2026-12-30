package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	hostAskResultLimit  = 8 << 20
	hostAskFrames       = 256
	hostAskWriteTimeout = 30 * time.Second
)

var (
	errAskerGone    = errors.New("the request that asked has ended")
	errAskSignedOut = errors.New("the session that asked has ended")
	errAskStopping  = errors.New("the server is stopping")
)

func writeServerStopping(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "stopping"})
}

// askWith waits for the answer to what send sends for the client.
func (s *RealtimeService) askWith(ctx context.Context, client *RealtimeClient, requestID string, send func()) (json.RawMessage, *hostError, error) {
	if !hostIDPattern.MatchString(requestID) {
		return nil, &hostError{Code: "invalid"}, nil
	}
	if !s.addAsker(client) {
		return nil, &hostError{Code: "busy"}, nil
	}
	defer s.dropAsker(client)
	if accounts.SessionRevoked(client.SessionID) {
		return nil, nil, errAskSignedOut
	}
	select {
	case <-s.stopping:
		return nil, nil, errAskStopping
	default:
	}
	latest := time.NewTimer(hostRequestTTL)
	defer latest.Stop()
	send()

	var pieces pieceReader
	streamID := ""
	for {
		var payload []byte
		select {
		case payload = <-client.Send:
		case <-latest.C:
			return nil, &hostError{Code: "timeout"}, nil
		case <-ctx.Done():
			return nil, nil, errAskerGone
		case <-s.stopping:
			// The computer may be doing it already, so "try again" would be wrong. An answer that is here counts.
			select {
			case payload = <-client.Send:
			default:
				return nil, &hostError{Code: "timeout"}, nil
			}
		case <-client.Done:
			if accounts.SessionRevoked(client.SessionID) {
				return nil, nil, errAskSignedOut
			}
			return nil, &hostError{Code: "internal_error"}, nil
		}
		var got hostFrame
		if json.Unmarshal(payload, &got) != nil {
			continue
		}
		switch {
		case got.Type == "host.unavailable":
			return nil, &hostError{Code: got.Reason}, nil
		case got.Type == "host.answer" && (got.OK == nil || !*got.OK):
			if got.Error == nil {
				return nil, &hostError{Code: "invalid_answer"}, nil
			}
			return nil, got.Error, nil
		case got.Type == "host.answer":
			if got.StreamID == "" || !inPieces(got.Result) {
				if len(got.Result) == 0 {
					return json.RawMessage("null"), nil, nil
				}
				return got.Result, nil, nil
			}
			streamID = got.StreamID
		case streamID == "" || got.StreamID != streamID:
		case got.Type == "host.stream":
			whole, code := pieces.add(got.Data)
			if code != "" {
				return nil, &hostError{Code: code}, nil
			}
			if whole != nil {
				return whole, nil, nil
			}
		case got.Type == "host.stream_close":
			if got.Reason == "closed" || !hostErrorCodePattern.MatchString(got.Reason) {
				return nil, &hostError{Code: "invalid_answer"}, nil
			}
			return nil, &hostError{Code: got.Reason}, nil
		}
	}
}

// addAsker makes a client reachable for the answer to its request. It is on no list of connected clients, so it is
// no presence and hears nothing else.
func (s *RealtimeService) addAsker(client *RealtimeClient) bool {
	client.asker = true
	client.Send, client.Done = make(chan []byte, hostAskFrames), make(chan struct{})
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if s.askers[client.SessionID] >= hostAskedPerConnection {
		return false
	}
	s.askers[client.SessionID]++
	client.ConnectionID = s.newConnectionID()
	s.connections[client.ConnectionID] = client
	return true
}

func (s *RealtimeService) dropAsker(client *RealtimeClient) {
	s.Mu.Lock()
	delete(s.connections, client.ConnectionID)
	if s.askers[client.SessionID]--; s.askers[client.SessionID] <= 0 {
		delete(s.askers, client.SessionID)
	}
	s.Mu.Unlock()
	client.end()
	go s.hostControlGone(client, false)
}

func inPieces(result json.RawMessage) bool {
	var marker struct {
		InPieces bool `json:"in_pieces"`
	}
	return json.Unmarshal(result, &marker) == nil && marker.InPieces
}

// pieceReader puts a result back together that its computer sent in order, because it was too large for one frame.
type pieceReader struct {
	next, pieces int
	text         bytes.Buffer
}

// add answers with the result once its last piece is here, or with the code of what is wrong.
func (p *pieceReader) add(data json.RawMessage) (json.RawMessage, string) {
	var piece struct {
		Piece  *int    `json:"piece"`
		Pieces *int    `json:"pieces"`
		Data   *string `json:"data"`
	}
	if json.Unmarshal(data, &piece) != nil || piece.Piece == nil || piece.Pieces == nil || piece.Data == nil {
		if p.next > 0 || len(data) == 0 {
			return nil, "invalid_answer"
		}
		return data, ""
	}
	if p.next == 0 {
		p.pieces = *piece.Pieces
	}
	if *piece.Piece != p.next || *piece.Pieces != p.pieces || p.next >= p.pieces {
		return nil, "invalid_answer"
	}
	part, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*piece.Data))
	if err != nil {
		return nil, "invalid_answer"
	}
	// Every piece but the last has the same size, so the first one tells whether the rest is worth waiting for.
	if p.text.Len()+len(part) > hostAskResultLimit || p.next == 0 && (p.pieces-1) > hostAskResultLimit/max(len(part), 1) {
		return nil, "too_large"
	}
	p.text.Write(part)
	if p.next++; p.next < p.pieces {
		return nil, ""
	}
	if !json.Valid(p.text.Bytes()) {
		return nil, "invalid_answer"
	}
	return p.text.Bytes(), ""
}
