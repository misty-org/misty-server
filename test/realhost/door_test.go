package realhost

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// door stands before the server and writes down everything the background program asked for that the server refused.
// Each side's own tests agree with themselves, so a field or a route that only one side knows shows up here.
type door struct {
	to      http.Handler
	mu      sync.Mutex
	refused []refusal
	// down makes the server unreachable, like a lost network.
	down    bool
	delayed func(*http.Request)
	// loses holds for a request that the server carries out and whose answer never arrives.
	loses  func(*http.Request) bool
	open   map[net.Conn]bool
	clicks int
}

type refusal struct {
	method, path, sent, answer string
	status                     int
}

func (r refusal) String() string {
	return fmt.Sprintf("%s %s = %d %s\n    sent %s", r.method, r.path, r.status, r.answer, tail(r.sent, 1500))
}

// expected are refusals that belong to the way things work.
var expected = []*regexp.Regexp{
	// A chat or a turn that isn't on the server yet.
	regexp.MustCompile(`^GET /v1/me/agent-sessions/[^/]+/turns 404 `),
	// Another agent of the same workspace has that title already, so it takes the next one.
	regexp.MustCompile(`^PUT /v1/me/workspaces/[^/]+/threads 409 `),
}

func (d *door) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	own := strings.HasPrefix(r.UserAgent(), "Go-http-client")
	d.mu.Lock()
	down, delayed, loses := d.down && !own, d.delayed, d.loses
	if own {
		// The server lets one address click only so fast, and a test makes a week's work ready at once. What the agents ask
		// keeps its address and its limits.
		d.clicks++
		r.RemoteAddr = fmt.Sprintf("198.19.%d.%d:4000", d.clicks/20/250%250, d.clicks/20%250+1)
	}
	d.mu.Unlock()
	if device := deviceOf(r); !own && device != "" {
		// Every computer of a test lives on this one, and each has an address of its own, as at home.
		sum := sha256.Sum256([]byte(device))
		r.RemoteAddr = fmt.Sprintf("198.18.%d.%d:4000", sum[0], sum[1]%250+1)
	}
	if down {
		cut(w)
		return
	}
	if own {
		d.to.ServeHTTP(w, r)
		return
	}
	if strings.Contains(r.Header.Get("Connection"), "pgrade") {
		d.to.ServeHTTP(&kept{ResponseWriter: w, door: d}, r)
		return
	}
	if delayed != nil {
		delayed(r)
	}
	sent, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(sent))
	if loses != nil && loses(r) {
		d.to.ServeHTTP(httptest.NewRecorder(), r)
		cut(w)
		return
	}
	seen := &seen{ResponseWriter: w, status: http.StatusOK}
	d.to.ServeHTTP(seen, r)
	// Nobody waits for the answer any more, because the program ended.
	if seen.status < 400 || r.Context().Err() != nil {
		return
	}
	// It renews its sign-in and asks again. That happens when a test lasts long, or its computer slept.
	if seen.status == http.StatusUnauthorized && expired(r) {
		return
	}
	line := fmt.Sprintf("%s %s %d %s", r.Method, r.URL.Path, seen.status, seen.said.String())
	for _, fine := range expected {
		if fine.MatchString(line) {
			return
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refused = append(d.refused, refusal{r.Method, r.URL.RequestURI(), string(sent), seen.said.String(), seen.status})
}

// expired says whether the sign-in a request came with is too old.
func expired(r *http.Request) bool {
	until, _ := claims(r)["exp"].(float64)
	return until > 0 && float64(time.Now().Unix()) >= until
}

// deviceOf is the key of the device that a request was signed in with.
func deviceOf(r *http.Request) string {
	key, _ := claims(r)["cnf"].(map[string]any)
	id, _ := key["jkt"].(string)
	return id
}

// claims are what the sign-in of a request says.
func claims(r *http.Request) map[string]any {
	var said map[string]any
	if parts := strings.Split(r.Header.Get("Authorization"), "."); len(parts) == 3 {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(raw, &said)
	}
	return said
}

// setDown takes the network away, with the connections that are open, or gives it back.
func (d *door) setDown(down bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
	if down {
		for connection := range d.open {
			_ = connection.Close()
		}
		clear(d.open)
	}
}

func (d *door) lose(which func(*http.Request) bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.loses = which
}

// cut ends a connection without an answer.
func cut(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if connection, _, err := hijacker.Hijack(); err == nil {
			_ = connection.Close()
		}
	}
}

// kept remembers a connection that stays open, so that it can be lost.
type kept struct {
	http.ResponseWriter
	door *door
}

func (k *kept) Unwrap() http.ResponseWriter { return k.ResponseWriter }

func (k *kept) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	connection, both, err := http.NewResponseController(k.ResponseWriter).Hijack()
	if err == nil {
		k.door.mu.Lock()
		if k.door.open == nil {
			k.door.open = map[net.Conn]bool{}
		}
		k.door.open[connection] = true
		k.door.mu.Unlock()
	}
	return connection, both, err
}

// allow takes the refusals a test provoked on purpose off the list, and answers how many there were.
func (d *door) allow(pattern string) int {
	fine := regexp.MustCompile(pattern)
	d.mu.Lock()
	defer d.mu.Unlock()
	left := d.refused[:0]
	taken := 0
	for _, r := range d.refused {
		if fine.MatchString(fmt.Sprintf("%s %s %d %s", r.method, r.path, r.status, r.answer)) {
			taken++
		} else {
			left = append(left, r)
		}
	}
	d.refused = left
	return taken
}

func (d *door) check(t *testing.T) {
	// A message may be finished a second time, after a restart for one. The server says that it is over already.
	d.allow(`^POST /v1/me/queued-messages/\S+/finish 404 `)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.refused {
		t.Errorf("the server refused the background program: %s", r)
	}
}

type seen struct {
	http.ResponseWriter
	status int
	said   bytes.Buffer
}

func (s *seen) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

func (s *seen) Write(part []byte) (int, error) {
	if s.status >= 400 {
		s.said.Write(part)
	}
	return s.ResponseWriter.Write(part)
}

func (s *seen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *seen) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (s *seen) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}
