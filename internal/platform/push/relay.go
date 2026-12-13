package push

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	relayKeyChangedWait = 15 * time.Minute
	relaySignatureWait  = 5 * time.Minute
	relayTargetCache    = 50000
)

type RelayAlerts interface {
	OpenPushRelayAlert(ctx context.Context) error
	ClosePushRelayAlert(ctx context.Context) error
}

type Relay struct {
	Base   *url.URL
	Origin string
	Key    ed25519.PrivateKey
	Client *http.Client
	Now    func() time.Time
	Alerts RelayAlerts

	mu      sync.Mutex
	targets map[[32]byte]string
	alerted bool
}

type RelayError struct {
	Status int
	Code   string
	Reason string
}

func (e *RelayError) Error() string {
	if e.Status == 0 {
		return "push relay unreachable: " + e.Reason
	}
	return fmt.Sprintf("push relay answered %d %s %s", e.Status, e.Code, e.Reason)
}

type relayReply struct {
	status     int
	answer     RelayAnswer
	body       []byte
	retryAfter time.Duration
}

func NewRelay(base *url.URL, origin string, key ed25519.PrivateKey) *Relay {
	transport := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
	}
	return &Relay{Base: base, Origin: origin, Key: key, Client: &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (r *Relay) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Relay) call(ctx context.Context, route string, payload any) (relayReply, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return relayReply{}, err
	}
	address := strings.TrimRight(r.Base.String(), "/") + route
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return relayReply{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if err := SignRelayRequest(request, route, r.Origin, r.Key, body, r.now()); err != nil {
		return relayReply{}, err
	}
	response, err := r.Client.Do(request)
	if err != nil {
		return relayReply{}, err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, RelayMaxBody))
	reply := relayReply{status: response.StatusCode, body: raw, retryAfter: retryAfter(response.Header.Get("Retry-After"))}
	if response.StatusCode != http.StatusOK {
		_ = json.Unmarshal(raw, &reply.answer)
		if len(reply.answer.Code) > 40 {
			reply.answer.Code = ""
		}
		if len(reply.answer.Reason) > 80 {
			reply.answer.Reason = ""
		}
	}
	return reply, nil
}

func (r *Relay) Link(ctx context.Context, relink bool) (RelayLinkAnswer, error) {
	reply, err := r.call(ctx, RelayLinkRoute, RelayLinkRequest{Relink: relink})
	if err != nil {
		return RelayLinkAnswer{}, &RelayError{Reason: err.Error()}
	}
	if reply.status != http.StatusOK {
		return RelayLinkAnswer{}, &RelayError{Status: reply.status, Code: reply.answer.Code, Reason: reply.answer.Reason}
	}
	var answer RelayLinkAnswer
	if err := json.Unmarshal(reply.body, &answer); err != nil || !answer.Linked {
		return RelayLinkAnswer{}, &RelayError{Status: reply.status, Code: RelayInvalid}
	}
	r.mu.Lock()
	r.targets = nil
	r.mu.Unlock()
	r.keyRestored(ctx, true)
	return answer, nil
}

func appleKind(kind string) bool {
	switch kind {
	case db.PushKindAPNs, db.PushKindAPNsStart, db.PushKindAPNsActivity:
		return true
	}
	return false
}

func targetPrint(due db.DuePush) [32]byte {
	return sha256.Sum256([]byte(strings.Join([]string{due.TargetID, due.Kind, due.Environment, due.Token}, "\n")))
}

func (r *Relay) cached(mark [32]byte) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.targets[mark]
}

func (r *Relay) remember(mark [32]byte, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.targets == nil || len(r.targets) >= relayTargetCache {
		r.targets = map[[32]byte]string{}
	}
	r.targets[mark] = target
}

func (r *Relay) forget(mark [32]byte) {
	r.mu.Lock()
	delete(r.targets, mark)
	r.mu.Unlock()
}

func (r *Relay) register(ctx context.Context, due db.DuePush, mark [32]byte) (string, *Outcome) {
	reply, err := r.call(ctx, RelayTargetsRoute, RelayTargetRequest{Kind: due.Kind, Environment: due.Environment, Token: due.Token})
	if err != nil {
		return "", &Outcome{Kind: Retry, Reason: "relay_unreachable"}
	}
	if reply.status != http.StatusOK {
		outcome := r.outcome(ctx, reply)
		return "", &outcome
	}
	var answer RelayTargetAnswer
	if err := json.Unmarshal(reply.body, &answer); err != nil || answer.Target == "" || len(answer.Target) > 1024 {
		return "", &Outcome{Kind: Retry, Reason: "relay_answer"}
	}
	r.remember(mark, answer.Target)
	return answer.Target, nil
}

func (r *Relay) push(ctx context.Context, target string, due db.DuePush, notice Notice) (relayReply, error) {
	body, err := json.Marshal(notice)
	if err != nil {
		return relayReply{}, err
	}
	return r.call(ctx, RelayPushRoute, RelayPushRequest{Target: target, ExpiresAt: due.ExpiresAt.Unix(), Notice: body})
}

func (r *Relay) Send(ctx context.Context, due db.DuePush, notice Notice) Outcome {
	if !appleKind(due.Kind) {
		return Outcome{Kind: Dropped, Reason: "kind"}
	}
	if _, err := json.Marshal(notice); err != nil {
		return Outcome{Kind: Dropped, Reason: "notice"}
	}
	mark := targetPrint(due)
	target := r.cached(mark)
	fresh := target == ""
	if fresh {
		var failed *Outcome
		if target, failed = r.register(ctx, due, mark); failed != nil {
			return *failed
		}
	}
	reply, err := r.push(ctx, target, due, notice)
	if err == nil && reply.status == http.StatusNotFound && reply.answer.Code == RelayUnknownTarget && !fresh {
		r.forget(mark)
		var failed *Outcome
		if target, failed = r.register(ctx, due, mark); failed != nil {
			return *failed
		}
		reply, err = r.push(ctx, target, due, notice)
	}
	if err != nil {
		return Outcome{Kind: Retry, Reason: "relay_unreachable"}
	}
	outcome := r.outcome(ctx, reply)
	if outcome.Kind == Gone || reply.status == http.StatusNotFound {
		r.forget(mark)
	}
	return outcome
}

func (r *Relay) outcome(ctx context.Context, reply relayReply) Outcome {
	reason := "relay_" + strconv.Itoa(reply.status)
	if reply.answer.Code != "" {
		reason += "_" + reply.answer.Code
	}
	if reply.answer.Reason != "" {
		reason += "_" + reply.answer.Reason
	}
	switch reply.status {
	case http.StatusOK:
		r.keyRestored(ctx, false)
		return Outcome{Kind: Sent}
	case http.StatusGone:
		return Outcome{Kind: Gone, Reason: reason}
	case http.StatusConflict:
		r.keyChanged(ctx)
		return Outcome{Kind: Retry, RetryAfter: relayKeyChangedWait, Reason: reason}
	case http.StatusUnauthorized:
		return Outcome{Kind: Retry, RetryAfter: relaySignatureWait, Reason: reason}
	case http.StatusTooManyRequests:
		return Outcome{Kind: Retry, RetryAfter: max(reply.retryAfter, time.Minute), Reason: reason}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return Outcome{Kind: Dropped, Reason: reason}
	case http.StatusNotFound:
		return Outcome{Kind: Retry, Reason: reason}
	}
	return Outcome{Kind: Retry, RetryAfter: reply.retryAfter, Reason: reason}
}

func (r *Relay) keyChanged(ctx context.Context) {
	r.mu.Lock()
	already := r.alerted
	r.alerted = true
	r.mu.Unlock()
	if already {
		return
	}
	log.Printf("push: the relay knows %s by an earlier signing key; iPhone pushes wait until the server is re-linked", r.Origin)
	if r.Alerts != nil {
		if err := r.Alerts.OpenPushRelayAlert(ctx); err != nil {
			log.Printf("push: record the relay alert: %v", err)
		}
	}
}

func (r *Relay) keyRestored(ctx context.Context, always bool) {
	r.mu.Lock()
	was := r.alerted
	r.alerted = false
	r.mu.Unlock()
	if (!was && !always) || r.Alerts == nil {
		return
	}
	if err := r.Alerts.ClosePushRelayAlert(ctx); err != nil {
		log.Printf("push: clear the relay alert: %v", err)
	}
}

func IsRelayKeyChanged(err error) bool {
	var relayErr *RelayError
	return errors.As(err, &relayErr) && relayErr.Code == RelayKeyChanged
}
