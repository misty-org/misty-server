package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Agents call a tool every second or so, many of them on one computer, and each call asks the server more than one
// thing. Counted by address and route like a person's clicks, a few of them would use up the limit and get everyone at
// the address blocked. So what agents and the program that runs them ask is counted by the credential they show: each
// run has its own pass. A computer's own credential starts, follows and ends all of its runs, so it has room for many of
// them. The address has a much higher limit, for whoever makes up credentials.
const (
	agentRequestLimit        = 3000
	agentHostRequestLimit    = 12000
	agentAddressRequestLimit = 30000
	// agentRefusedLimit is how many wrong or expired credentials an address may show a minute before they count as abuse.
	agentRefusedLimit = 300
)

var agentRoutes = []string{"runs", "bots", "queued-messages", "agent-sessions", "memory-refresh", "memory-brief"}

type agentLimiter struct{ run, host, address, refused *SlidingWindowLimiter }

func newAgentLimiter() agentLimiter {
	return agentLimiter{
		run:     NewSlidingWindowLimiter(agentRequestLimit, time.Minute).Named("agent-run"),
		host:    NewSlidingWindowLimiter(agentHostRequestLimit, time.Minute).Named("agent-host"),
		address: NewSlidingWindowLimiter(agentAddressRequestLimit, time.Minute).Named("agent-address"),
		refused: NewSlidingWindowLimiter(agentRefusedLimit, time.Minute).Named("agent-refused"),
	}
}

func isAgentRequest(r *http.Request) bool {
	// Only what RunPassMiddleware has checked is a pass. The same words in a cookie, or under another scheme, would get a
	// sign-in many more tries.
	if _, ok := runPassBearerToken(r); ok {
		return true
	}
	path, ok := strings.CutPrefix(strings.TrimPrefix(r.URL.Path, "/v1"), "/me/")
	if !ok || requestCredential(r) == "" {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	for _, route := range agentRoutes {
		if first == route {
			return true
		}
	}
	return false
}

func (l *APIRateLimiter) serveAgent(w http.ResponseWriter, r *http.Request, next http.Handler) {
	address, now := "ip:"+ClientIPFromRequest(r), l.Now()
	asker := l.agents.host
	if _, ok := runPassBearerToken(r); ok {
		asker = l.agents.run
	}
	allowed, retryAfter := l.agents.address.Allow(address, now)
	if allowed {
		allowed, retryAfter = asker.Allow(RateLimitIdentity(r), now)
	}
	if !allowed {
		w.Header().Set("X-Misty-RateLimit-Scope", "run")
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(retryAfter)))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	answer := &statusSeen{ResponseWriter: w}
	next.ServeHTTP(answer, r)
	if answer.status != http.StatusUnauthorized || l.abuse == nil {
		return
	}
	if fine, _ := l.agents.refused.Allow(address, now); !fine {
		l.abuse.RecordRejection(ClientIPFromRequest(r))
	}
}

// statusSeen remembers how a request was answered.
type statusSeen struct {
	http.ResponseWriter
	status int
}

func (s *statusSeen) WriteHeader(status int) {
	if s.status == 0 {
		s.status = status
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusSeen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusSeen) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}
