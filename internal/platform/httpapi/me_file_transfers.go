package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	fileTransferRouteTTL      = 15 * time.Minute
	fileTransferLazyPurgeSpan = time.Minute
)

var (
	filePartNumber = regexp.MustCompile(`^[0-9]{1,9}$`)
	fileHash       = regexp.MustCompile(`^[0-9A-Fa-f]{64}$`)

	internalTransferTransportOnce sync.Once
	internalTransferTransport     *http.Transport

	fileTransferLazyPurgeMu sync.Mutex
	fileTransferLastPurge   time.Time
)

type fileTransferRouteCheckedKey struct{}

func fileTransferProxyTransport() *http.Transport {
	internalTransferTransportOnce.Do(func() {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = internalDialContext
		transport.MaxIdleConns = 128
		transport.MaxIdleConnsPerHost = 32
		transport.ResponseHeaderTimeout = 0
		internalTransferTransport = transport
	})
	return internalTransferTransport
}

func lazyPurgeFileTransferRoutes(database *db.Database) {
	if database == nil || database.Conn == nil {
		return
	}
	now := time.Now()
	fileTransferLazyPurgeMu.Lock()
	if now.Sub(fileTransferLastPurge) < fileTransferLazyPurgeSpan {
		fileTransferLazyPurgeMu.Unlock()
		return
	}
	fileTransferLastPurge = now
	fileTransferLazyPurgeMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = database.PurgeExpiredFileTransferRoutes(ctx, 200)
	}()
}

func extractFileTransferID(method, path string) (string, bool) {
	if method != http.MethodPut && method != http.MethodGet && method != http.MethodDelete {
		return "", false
	}
	rest, ok := strings.CutPrefix(path, "/v1/me/files/transfers/")
	if !ok || rest == "" {
		return "", false
	}
	parts := strings.Split(rest, "/")
	switch {
	case method == http.MethodDelete && len(parts) == 1 && parts[0] != "":
		return parts[0], true
	case (method == http.MethodPut || method == http.MethodGet) && len(parts) == 3 && parts[0] != "" && parts[1] == "parts" && parts[2] != "":
		return parts[0], true
	default:
		return "", false
	}
}

func (s *RealtimeService) FileTransferProxyMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s == nil || s.InternalURL() == "" {
				next.ServeHTTP(w, r)
				return
			}
			transferID, ok := extractFileTransferID(r.Method, r.URL.Path)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			if s.tryProxyFileTransfer(w, r, s.database, transferID) {
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), fileTransferRouteCheckedKey{}, true)))
		})
	}
}

func (s *RealtimeService) tryProxyFileTransfer(w http.ResponseWriter, r *http.Request, database *db.Database, transferID string) bool {
	if s == nil || database == nil || database.Conn == nil || transferID == "" {
		return false
	}
	if checked, _ := r.Context().Value(fileTransferRouteCheckedKey{}).(bool); checked {
		return false
	}
	if s.transfers.has(transferID) {
		return false
	}
	selfURL := s.InternalURL()
	if selfURL == "" {
		return false
	}
	ownerURL, found, err := database.FileTransferRouteOwner(r.Context(), transferID)
	if err != nil || !found || ownerURL == "" || ownerURL == selfURL {
		return false
	}
	if r.Header.Get(InternalHopHeader) != "" {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "internal_proxy_loop"})
		return true
	}
	target, err := ParseInternalURL(ownerURL)
	if err != nil || target == nil {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "invalid_internal_route"})
		return true
	}
	if controller := http.NewResponseController(w); controller != nil {
		until := time.Now().Add(s.transfers.limit + transferAnswerTime)
		_ = controller.SetReadDeadline(until)
		_ = controller.SetWriteDeadline(until)
	}
	proxy := &httputil.ReverseProxy{
		Transport:     fileTransferProxyTransport(),
		FlushInterval: -1,
		Rewrite: func(out *httputil.ProxyRequest) {
			out.SetURL(target)
			out.Out.URL.Path = out.In.URL.Path
			out.Out.URL.RawPath = out.In.URL.RawPath
			out.Out.URL.RawQuery = out.In.URL.RawQuery
			out.SetXForwarded()
			out.Out.Header.Set(InternalHopHeader, "1")
		},
		ModifyResponse: func(resp *http.Response) error {
			for _, header := range []string{
				"X-Request-ID",
				"Access-Control-Allow-Origin",
				"Access-Control-Allow-Credentials",
				"Access-Control-Expose-Headers",
				"Vary",
			} {
				if w.Header().Get(header) != "" {
					resp.Header.Del(header)
				}
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
			rw.Header().Set("Cache-Control", "no-store")
			writeJSON(rw, http.StatusBadGateway, map[string]string{"code": "transfer_owner_unavailable"})
		},
	}
	proxy.ServeHTTP(w, r)
	return true
}

func writeTransferError(w http.ResponseWriter, err error) {
	var refusal *transferRefusal
	if !errors.As(err, &refusal) {
		writeQueueError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if refusal == errTransferTooOften {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, refusal.status, map[string]string{"code": refusal.code})
}

// CreateFileTransfer opens the way for one file or folder from one of the person's devices to another.
func CreateFileTransfer(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, _, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		var body struct {
			From string `json:"from_device_id"`
			To   string `json:"to_device_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		from, to := strings.ToLower(strings.TrimSpace(body.From)), strings.ToLower(strings.TrimSpace(body.To))
		if !db.ValidDeviceID(from) || !db.ValidDeviceID(to) || from == to {
			writeQueueError(w, db.ErrOwnerSyncInvalid)
			return
		}
		devices, err := database.AccountDevices(r.Context(), userID)
		if err != nil {
			writeQueueError(w, err)
			return
		}
		known := 0
		for _, device := range devices {
			if device.ID == from || device.ID == to {
				known++
			}
		}
		if known != 2 {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "unknown_device"})
			return
		}
		id, err := realtime.transfers.create(userID, from, to)
		switch {
		case errors.Is(err, errTransferStopped):
			writeServerStopping(w)
		case err != nil:
			writeTransferError(w, err)
		default:
			if ownerURL := realtime.InternalURL(); ownerURL != "" && database != nil && database.Conn != nil {
				if err := database.PutFileTransferRoute(r.Context(), id, ownerURL, time.Now().UTC().Add(fileTransferRouteTTL)); err != nil {
					realtime.transfers.remove(id)
					writeQueueError(w, err)
					return
				}
				lazyPurgeFileTransferRoutes(database)
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]string{"id": id})
		}
	}
}

func StopFileTransfer(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		transferID := chi.URLParam(r, "transferID")
		if realtime.tryProxyFileTransfer(w, r, database, transferID) {
			return
		}
		userID, bound, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		end := transferEnd{user: userID, device: bound.DeviceID}
		if err := realtime.transfers.stop(transferID, end); err != nil {
			writeTransferError(w, err)
			return
		}
		if realtime.InternalURL() != "" && database != nil && database.Conn != nil {
			_ = database.DeleteFileTransferRoute(r.Context(), transferID)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func SendFilePart(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		transferID := chi.URLParam(r, "transferID")
		if realtime.tryProxyFileTransfer(w, r, database, transferID) {
			return
		}
		refusal := &earlyAnswer{ResponseWriter: w}
		end, part, ok := filePartRequest(refusal, r, database)
		if !ok {
			refusal.send(r)
			return
		}
		realtime.transfers.sendPart(w, r, transferID, end, part)
	}
}

func ReceiveFilePart(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		transferID := chi.URLParam(r, "transferID")
		if realtime.tryProxyFileTransfer(w, r, database, transferID) {
			return
		}
		if end, part, ok := filePartRequest(w, r, database); ok {
			realtime.transfers.receivePart(w, r, transferID, end, part)
		}
	}
}

func filePartRequest(w http.ResponseWriter, r *http.Request, database *db.Database) (transferEnd, int, bool) {
	userID, bound, ok := queueRequester(w, r, database)
	if !ok {
		return transferEnd{}, 0, false
	}
	raw := chi.URLParam(r, "part")
	part, err := strconv.Atoi(raw)
	if err != nil || !filePartNumber.MatchString(raw) {
		writeQueueError(w, db.ErrOwnerSyncInvalid)
		return transferEnd{}, 0, false
	}
	return transferEnd{user: userID, device: bound.DeviceID, session: security.SessionPublicID(accounts.SessionID(r))}, part, true
}

// earlyAnswer is an answer to a sender that may still be sending. Closing the connection on it would often lose the
// answer, so what still comes is thrown away for a moment.
type earlyAnswer struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (a *earlyAnswer) WriteHeader(status int) { a.status = status }

func (a *earlyAnswer) Write(p []byte) (int, error) { return a.body.Write(p) }

func (a *earlyAnswer) send(r *http.Request) {
	control := http.NewResponseController(a.ResponseWriter)
	_ = control.EnableFullDuplex()
	a.Header().Set("Connection", "close")
	a.Header().Set("Content-Length", strconv.Itoa(a.body.Len()))
	a.ResponseWriter.WriteHeader(a.status)
	_, _ = a.ResponseWriter.Write(a.body.Bytes())
	_ = control.Flush()
	_ = control.SetReadDeadline(time.Now().Add(transferLinger))
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, transferPartLimit))
}

func refusePart(w http.ResponseWriter, r *http.Request, err error) {
	refusal := &earlyAnswer{ResponseWriter: w}
	writeTransferError(refusal, err)
	refusal.send(r)
}

func (f *fileTransfers) sendPart(w http.ResponseWriter, r *http.Request, id string, end transferEnd, part int) {
	last, hash := r.Header.Get(transferLastHeader) != "", r.Header.Get(transferHashHeader)
	switch {
	case r.ContentLength < 0:
		refusePart(w, r, errTransferNoLength)
		return
	case r.ContentLength > transferPartLimit:
		refusePart(w, r, errTransferTooLarge)
		return
	case last && (r.Header.Get(transferLastHeader) != "1" || !fileHash.MatchString(hash)):
		refusePart(w, r, db.ErrOwnerSyncInvalid)
		return
	}
	// The server's own read limit is shorter than the wait for the reader and the part together.
	control, until := http.NewResponseController(w), time.Now().Add(f.limit)
	_ = control.SetReadDeadline(until)
	_ = control.SetWriteDeadline(until.Add(transferAnswerTime))
	err := f.send(r.Context(), id, end, &transferPut{part: part, size: int(r.ContentLength), last: last, hash: hash,
		body: r.Body, control: control, until: until})
	if err != nil {
		refusePart(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (f *fileTransfers) receivePart(w http.ResponseWriter, r *http.Request, id string, end transferEnd, part int) {
	// A read that times out ends the request's context, so it has to outlast the wait and the part.
	control, until := http.NewResponseController(w), time.Now().Add(f.limit)
	_ = control.SetReadDeadline(until.Add(transferAnswerTime))
	_ = control.SetWriteDeadline(until.Add(transferAnswerTime))
	if err := f.receive(w, r, id, end, part, until); err != nil {
		writeTransferError(w, err)
	}
}
