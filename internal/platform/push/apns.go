package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	appleProductionHost = "https://api.push.apple.com"
	appleSandboxHost    = "https://api.sandbox.push.apple.com"
	appleTokenReuse     = 20 * time.Minute
	activityStale       = 15 * time.Minute
	activityDismissal   = 15 * time.Minute
	ActivityAttributes  = "MistyTurnActivityAttributes"
)

type APNs struct {
	TeamID   string
	KeyID    string
	BundleID string
	Key      *ecdsa.PrivateKey
	Client   *http.Client
	Hosts    map[string]string
	Now      func() time.Time

	mu     sync.Mutex
	token  string
	minted time.Time
}

func NewAPNs(teamID, keyID, bundleID string, key *ecdsa.PrivateKey) *APNs {
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)
	transport := &http.Transport{
		Protocols:             protocols,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       5 * time.Minute,
	}
	return &APNs{TeamID: teamID, KeyID: keyID, BundleID: bundleID, Key: key,
		Client: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
}

func (a *APNs) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *APNs) host(environment string) string {
	if host := a.Hosts[environment]; host != "" {
		return host
	}
	if environment == db.PushEnvironmentSandbox {
		return appleSandboxHost
	}
	return appleProductionHost
}

func (a *APNs) providerToken() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if a.token != "" && now.Sub(a.minted) < appleTokenReuse && !now.Before(a.minted) {
		return a.token, nil
	}
	token, err := es256JWT(map[string]any{"alg": "ES256", "kid": a.KeyID}, map[string]any{"iss": a.TeamID, "iat": now.Unix()}, a.Key)
	if err != nil {
		return "", err
	}
	a.token, a.minted = token, now
	return token, nil
}

func (a *APNs) forgetToken() {
	a.mu.Lock()
	a.token = ""
	a.mu.Unlock()
}

type AppleRequest struct {
	PushType string
	Priority int
	Topic    string
	Payload  []byte
}

func BuildAppleRequest(bundleID, kind string, notice Notice, now time.Time) (AppleRequest, error) {
	aps := map[string]any{}
	request := AppleRequest{Topic: bundleID}
	switch notice.delivery(kind) {
	case deliverActivity:
		request.PushType, request.Topic, request.Priority = "liveactivity", bundleID+".push-type.liveactivity", 10
		event := "update"
		switch {
		case kind == db.PushKindAPNsStart:
			event = "start"
		case notice.Code == TurnFinished || notice.Code == TurnStopped:
			event = "end"
		case notice.Code == TurnRunning:
			request.Priority = 5
		}
		aps["timestamp"] = now.Unix()
		aps["event"] = event
		// Keep the ActivityKit Codable names in Shared/MistyWidgetModels.swift.
		phase := "working"
		switch notice.Code {
		case TurnWaiting:
			phase = "waiting"
		case TurnFinished:
			phase = "finished"
		case TurnStopped:
			phase = "stopped"
		}
		aps["content-state"] = map[string]any{"code": notice.Code, "state": phase, "doing": notice.Doing, "at": notice.At, "startedAt": notice.At}
		if event == "end" {
			aps["dismissal-date"] = now.Add(activityDismissal).Unix()
		} else {
			aps["stale-date"] = now.Add(activityStale).Unix()
		}
		if event == "start" {
			aps["attributes-type"] = ActivityAttributes
			agent, title := notice.Agent, notice.Title
			if agent == "" {
				agent = "Agent"
			}
			if title == "" {
				title = "Agent thread"
			}
			aps["attributes"] = map[string]any{"agent": agent, "title": title, "route": notice.Route, "thread": title,
				"threadId": notice.Thread, "spaceId": notice.Space, "channelId": notice.Channel, "mark": string([]rune(agent)[0])}
			aps["input-push-token"] = 1
		}
		if event == "start" || notice.Code == TurnWaiting {
			title, body := notice.alert()
			aps["alert"] = map[string]any{"title": title, "body": body}
		}
	case deliverSilent:
		request.PushType, request.Priority = "background", 5
		aps["content-available"] = 1
	default:
		request.PushType, request.Priority = "alert", 10
		title, body := notice.alert()
		alert := map[string]any{"title": title}
		if body != "" {
			alert["body"] = body
		}
		aps["alert"] = alert
		aps["interruption-level"] = notice.interruption()
		if notice.interruption() != "passive" {
			aps["sound"] = "default"
		}
		if notice.Thread != "" {
			aps["thread-id"] = notice.Thread
		} else if notice.Channel != "" {
			aps["thread-id"] = notice.Space + "/" + notice.Channel
		}
	}
	payload, err := json.Marshal(map[string]any{"aps": aps, "misty": notice})
	if err != nil {
		return AppleRequest{}, err
	}
	if len(payload) > 4096 {
		return AppleRequest{}, ErrInvalidNotice
	}
	request.Payload = payload
	return request, nil
}

func collapseID(collapse string) string {
	sum := sha256.Sum256([]byte(collapse))
	return hex.EncodeToString(sum[:])[:64]
}

func (a *APNs) Send(ctx context.Context, due db.DuePush, notice Notice) Outcome {
	built, err := BuildAppleRequest(a.BundleID, due.Kind, notice, a.now())
	if err != nil {
		return Outcome{Kind: Dropped, Reason: "notice"}
	}
	token, err := a.providerToken()
	if err != nil {
		return Outcome{Kind: Retry, Reason: "provider_token"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.host(due.Environment)+"/3/device/"+due.Token, bytes.NewReader(built.Payload))
	if err != nil {
		return Outcome{Kind: Gone, Reason: "token"}
	}
	request.Header.Set("Authorization", "bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("apns-push-type", built.PushType)
	request.Header.Set("apns-topic", built.Topic)
	request.Header.Set("apns-priority", strconv.Itoa(built.Priority))
	request.Header.Set("apns-expiration", strconv.FormatInt(due.ExpiresAt.Unix(), 10))
	request.Header.Set("apns-collapse-id", collapseID(notice.PushCollapse()))
	response, err := a.Client.Do(request)
	if err != nil {
		return Outcome{Kind: Retry, Reason: "unreachable"}
	}
	defer response.Body.Close()
	var refusal struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&refusal)
	reason := "apns_" + strconv.Itoa(response.StatusCode)
	if refusal.Reason != "" && len(refusal.Reason) <= 40 {
		reason += "_" + refusal.Reason
	}
	switch response.StatusCode {
	case http.StatusOK:
		return Outcome{Kind: Sent}
	case http.StatusGone:
		return Outcome{Kind: Gone, Reason: reason}
	case http.StatusBadRequest:
		switch refusal.Reason {
		case "BadDeviceToken", "DeviceTokenNotForTopic", "Unregistered":
			return Outcome{Kind: Gone, Reason: reason}
		}
		return Outcome{Kind: Dropped, Reason: reason}
	case http.StatusForbidden:
		a.forgetToken()
		return Outcome{Kind: Retry, RetryAfter: time.Minute, Reason: reason}
	case http.StatusTooManyRequests:
		return Outcome{Kind: Retry, RetryAfter: max(retryAfter(response.Header.Get("Retry-After")), time.Minute), Reason: reason}
	case http.StatusRequestEntityTooLarge, http.StatusMethodNotAllowed, http.StatusNotFound:
		return Outcome{Kind: Dropped, Reason: reason}
	}
	if response.StatusCode >= 500 {
		return Outcome{Kind: Retry, RetryAfter: retryAfter(response.Header.Get("Retry-After")), Reason: reason}
	}
	return Outcome{Kind: Dropped, Reason: reason}
}
