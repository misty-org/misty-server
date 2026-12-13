package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	openRouterBaseURL    = "https://openrouter.ai/api/v1"
	elevenLabsBaseURL    = "https://api.elevenlabs.io/v1"
	coreMarkupPercent    = 125
	coreChatBodyLimit    = 8 << 20
	coreReplyLimit       = 32 << 20
	coreBodyReadTimeout  = time.Minute
	coreChargeTimeout    = 10 * time.Second
	coreFreeRouterModel  = "openrouter/free"
	coreFreeModelSuffix  = ":free"
	coreOnlineSuffix     = ":online"
	coreChargeKeyMaxSize = 200
)

type CoreRelayConfig struct {
	OpenRouterKey string
	ElevenLabsKey string
	OpenRouterURL string
	ElevenLabsURL string
	Client        *http.Client
}

func CoreRelayConfigFromEnv() CoreRelayConfig {
	return CoreRelayConfig{
		OpenRouterKey: strings.TrimSpace(config.Getenv("OPENROUTER_API_KEY")),
		ElevenLabsKey: strings.TrimSpace(config.Getenv("ELEVENLABS_API_KEY")),
	}
}

type CoreRelay struct {
	database *db.Database
	config   CoreRelayConfig
	client   *http.Client
	later    []time.Duration
}

func NewCoreRelay(database *db.Database, cfg CoreRelayConfig) *CoreRelay {
	if cfg.OpenRouterURL == "" {
		cfg.OpenRouterURL = openRouterBaseURL
	}
	if cfg.ElevenLabsURL == "" {
		cfg.ElevenLabsURL = elevenLabsBaseURL
	}
	cfg.OpenRouterURL = strings.TrimRight(cfg.OpenRouterURL, "/")
	cfg.ElevenLabsURL = strings.TrimRight(cfg.ElevenLabsURL, "/")
	client := cfg.Client
	if client == nil {
		client = coreHTTPClient()
	}
	return &CoreRelay{database: database, config: cfg, client: client,
		later: []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}}
}

func coreHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
	}}
}

func addCoreRoutePolicies(policies map[string]RateLimitPolicy) {
	policies["POST /core/chat/completions"] = RateLimitPolicy{Limit: 120, Window: time.Minute}
	policies["POST /core/transcription-token"] = RateLimitPolicy{Limit: 10, Window: time.Minute}
}

func writeCoreUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "core_unavailable"})
}

func writeCoreModelNotAllowed(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{"code": "core_model_not_allowed"})
}

func CoreModelFree(model string) bool {
	return model == coreFreeRouterModel || strings.HasSuffix(model, coreFreeModelSuffix)
}

type coreChat struct {
	model  string
	models []string
	stream bool
	extras bool
}

func readCoreChat(body map[string]json.RawMessage) (coreChat, bool) {
	var chat coreChat
	if json.Unmarshal(body["model"], &chat.model) != nil || strings.TrimSpace(chat.model) == "" {
		return chat, false
	}
	if raw, ok := body["models"]; ok && !jsonNull(raw) && json.Unmarshal(raw, &chat.models) != nil {
		return chat, false
	}
	if raw, ok := body["stream"]; ok && !jsonNull(raw) && json.Unmarshal(raw, &chat.stream) != nil {
		return chat, false
	}
	for _, name := range []string{"plugins", "web_search_options"} {
		if raw, ok := body[name]; ok && !jsonNull(raw) {
			chat.extras = true
		}
	}
	return chat, true
}

func jsonNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func CoreChatAllowed(model string, models []string, extras bool, access db.CoreAccess) bool {
	if access.MayUsePaid() {
		return true
	}
	if extras {
		return false
	}
	for _, name := range append([]string{model}, models...) {
		if !CoreModelFree(name) || strings.HasSuffix(name, coreOnlineSuffix) {
			return false
		}
	}
	return true
}

type coreBill struct {
	id    string
	cost  float64
	known bool
}

func (b *coreBill) readLine(line []byte) {
	data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' || (b.id != "" && !bytes.Contains(data, []byte(`"usage"`))) {
		return
	}
	b.readJSON(data)
}

func (b *coreBill) readJSON(data []byte) {
	var chunk struct {
		ID    string `json:"id"`
		Usage *struct {
			Cost *float64 `json:"cost"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &chunk) != nil {
		return
	}
	if chunk.ID != "" {
		b.id = chunk.ID
	}
	if chunk.Usage != nil && chunk.Usage.Cost != nil {
		b.cost, b.known = *chunk.Usage.Cost, true
	}
}

func CoreCents(costUSD float64) int64 {
	if !(costUSD > 0) || math.IsInf(costUSD, 0) {
		return 0
	}
	return int64(math.Ceil(costUSD*coreMarkupPercent - 1e-9))
}

func (c *CoreRelay) ChatCompletions() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, c.database)
		if !ok {
			return
		}
		if c.config.OpenRouterKey == "" {
			writeCoreUnavailable(w)
			return
		}
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(time.Now().Add(coreBodyReadTimeout))
		raw, err := io.ReadAll(io.LimitReader(r.Body, coreChatBodyLimit+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		if len(raw) > coreChatBodyLimit {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "request_too_large"})
			return
		}
		_ = controller.SetReadDeadline(time.Time{})
		_ = controller.SetWriteDeadline(time.Time{})
		var body map[string]json.RawMessage
		if json.Unmarshal(raw, &body) != nil || body == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		chat, valid := readCoreChat(body)
		if !valid {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		access, err := c.database.CoreAccessFor(r.Context(), userID)
		if err != nil {
			log.Printf("core: read access for %s: %v", userID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		if !CoreChatAllowed(chat.model, chat.models, chat.extras, access) {
			writeCoreModelNotAllowed(w)
			return
		}
		body["usage"] = json.RawMessage(`{"include":true}`)
		forwarded, err := json.Marshal(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		upstream, err := http.NewRequestWithContext(r.Context(), http.MethodPost, c.config.OpenRouterURL+"/chat/completions", bytes.NewReader(forwarded))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		upstream.Header.Set("Authorization", "Bearer "+c.config.OpenRouterKey)
		upstream.Header.Set("Content-Type", "application/json")
		upstream.Header.Set("HTTP-Referer", "https://mistysys.com")
		upstream.Header.Set("X-Title", "Misty")
		if chat.stream {
			upstream.Header.Set("Accept", "text/event-stream")
		}
		response, err := c.client.Do(upstream)
		if err != nil {
			if r.Context().Err() == nil {
				log.Printf("core: OpenRouter request failed: %v", err)
				writeJSON(w, http.StatusBadGateway, map[string]string{"code": "core_upstream_failed"})
			}
			return
		}
		defer response.Body.Close()
		var bill coreBill
		if chat.stream && response.StatusCode == http.StatusOK && strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
			bill = relayCoreStream(w, controller, response)
		} else {
			bill = relayCoreWhole(w, response)
		}
		if response.StatusCode == http.StatusOK {
			c.settle(userID, bill)
		}
	}
}

func copyCoreHeaders(w http.ResponseWriter, response *http.Response) {
	if kind := response.Header.Get("Content-Type"); kind != "" {
		w.Header().Set("Content-Type", kind)
	}
	w.Header().Set("Cache-Control", "no-store, no-transform")
}

func relayCoreStream(w http.ResponseWriter, controller *http.ResponseController, response *http.Response) coreBill {
	copyCoreHeaders(w, response)
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(response.StatusCode)
	_ = controller.Flush()
	var bill coreBill
	reader := bufio.NewReaderSize(response.Body, 64<<10)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			bill.readLine(line)
			if _, writeErr := w.Write(line); writeErr != nil {
				return bill
			}
			if reader.Buffered() == 0 {
				if flushErr := controller.Flush(); flushErr != nil {
					return bill
				}
			}
		}
		if err != nil {
			_ = controller.Flush()
			return bill
		}
	}
}

func relayCoreWhole(w http.ResponseWriter, response *http.Response) coreBill {
	var bill coreBill
	data, err := io.ReadAll(io.LimitReader(response.Body, coreReplyLimit))
	if err != nil && len(data) == 0 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "core_upstream_failed"})
		return bill
	}
	copyCoreHeaders(w, response)
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(data)
	if response.StatusCode == http.StatusOK {
		bill.readJSON(data)
	}
	return bill
}

func (c *CoreRelay) settle(userID string, bill coreBill) {
	if bill.known {
		if err := c.charge(userID, db.CoreChargeChat, bill.id, CoreCents(bill.cost)); err != nil {
			log.Printf("core: charge %s for generation %s: %v", userID, bill.id, err)
		}
		return
	}
	if bill.id != "" {
		go c.chargeLater(userID, bill.id)
	}
}

func coreChargeKey(kind, id string) (string, error) {
	if id == "" {
		random, err := security.GenerateSecureToken()
		if err != nil {
			return "", err
		}
		id = random
	}
	key := kind + ":" + id
	if len(key) > coreChargeKeyMaxSize {
		sum := sha256.Sum256([]byte(id))
		key = kind + ":sha256:" + hex.EncodeToString(sum[:])
	}
	return key, nil
}

func (c *CoreRelay) charge(userID, kind, id string, cents int64) error {
	if cents <= 0 {
		return nil
	}
	key, err := coreChargeKey(kind, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), coreChargeTimeout)
	defer cancel()
	return c.database.ChargeCore(ctx, userID, kind, key, cents)
}

func (c *CoreRelay) chargeLater(userID, id string) {
	for _, wait := range c.later {
		time.Sleep(wait)
		cost, found, err := c.generationCost(id)
		if err != nil || !found {
			continue
		}
		if err := c.charge(userID, db.CoreChargeChat, id, CoreCents(cost)); err != nil {
			log.Printf("core: charge %s for generation %s: %v", userID, id, err)
		}
		return
	}
	log.Printf("core: OpenRouter gave no cost for generation %s of %s", id, userID)
}

func (c *CoreRelay) generationCost(id string) (float64, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), coreChargeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.config.OpenRouterURL+"/generation?id="+url.QueryEscape(id), nil)
	if err != nil {
		return 0, false, err
	}
	request.Header.Set("Authorization", "Bearer "+c.config.OpenRouterKey)
	response, err := c.client.Do(request)
	if err != nil {
		return 0, false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return 0, false, nil
	}
	var out struct {
		Data struct {
			TotalCost *float64 `json:"total_cost"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&out); err != nil {
		return 0, false, err
	}
	if out.Data.TotalCost == nil {
		return 0, false, nil
	}
	return *out.Data.TotalCost, true, nil
}
