// Command applink is Misty's app, seen from the background program. The test copies it beside `misty-agents`, which
// answers only programs from its own folder, and tells it what the app does: one JSON order per line, and one JSON line
// back. What the messages look like it reads from messages.rs of the misty checkout (MISTY_MESSAGES).
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

type link struct {
	*shapes
	socket net.Conn
	mu     sync.Mutex
	next   uint64
	waits  map[uint64]chan any
}

var saying sync.Mutex

func say(line map[string]any) {
	raw, err := json.Marshal(line)
	if err != nil {
		raw, _ = json.Marshal(map[string]any{"id": line["id"], "error": err.Error()})
	}
	saying.Lock()
	defer saying.Unlock()
	fmt.Printf("APP %s\n", raw)
}

func open(shapes *shapes, path string) (*link, error) {
	socket, err := net.Dial("unix", path)
	if err != nil {
		return nil, err
	}
	l := &link{shapes: shapes, socket: socket, waits: map[uint64]chan any{}}
	go l.listen()
	_, err = l.ask(map[string]any{"Hello": map[string]any{"protocol": float64(shapes.protocol), "app_version": "test", "kind": "App"}})
	return l, err
}

func (l *link) ask(message any) (any, error) {
	wait := make(chan any, 1)
	l.mu.Lock()
	l.next++
	number := l.next
	raw, err := l.encode(make([]byte, 4), "Request", map[string]any{"req": float64(number), "body": message})
	if err == nil {
		l.waits[number] = wait
		binary.LittleEndian.PutUint32(raw, uint32(len(raw)-4))
		_, err = l.socket.Write(raw)
	}
	l.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case answer, ok := <-wait:
		result, _ := answer.(map[string]any)
		if reply, fine := result["Ok"]; ok && fine {
			return reply, nil
		}
		return nil, fmt.Errorf("%v", result["Err"])
	case <-time.After(60 * time.Second):
		return nil, fmt.Errorf("the background program didn't answer")
	}
}

func (l *link) listen() {
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for number, wait := range l.waits {
			delete(l.waits, number)
			close(wait)
		}
	}()
	lines, size := bufio.NewReader(l.socket), make([]byte, 4)
	for {
		if _, err := io.ReadFull(lines, size); err != nil {
			return
		}
		raw := make([]byte, binary.LittleEndian.Uint32(size))
		if _, err := io.ReadFull(lines, raw); err != nil {
			return
		}
		read, err := l.decode(raw, "HostFrame")
		if err != nil {
			fmt.Fprintln(os.Stderr, "the stand-in for the app can't read a message:", err)
			continue
		}
		frame, _ := read.(map[string]any)
		if reply, ok := frame["Reply"].(map[string]any); ok {
			number, _ := reply["req"].(uint64)
			l.mu.Lock()
			wait := l.waits[number]
			delete(l.waits, number)
			l.mu.Unlock()
			if wait != nil {
				wait <- reply["result"]
			}
		}
		// Only what a test listens to, since an agent's output alone is thousands of lines.
		event, _ := frame["Event"].(map[string]any)
		for name := range event {
			switch name {
			case "AppCall", "AgentNotice", "HostStopping", "Thread":
				say(map[string]any{"event": event})
			}
		}
	}
}

func main() {
	shapes, err := readShapes(config.Getenv("MISTY_MESSAGES"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	say(map[string]any{"ready": true})
	var now *link
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(nil, 32<<20)
	for lines.Scan() {
		var order struct {
			ID      int    `json:"id"`
			Do      string `json:"do"`
			Socket  string `json:"socket"`
			Message any    `json:"message"`
		}
		if err := json.Unmarshal(lines.Bytes(), &order); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer := func(more map[string]any, err error) {
			more["id"] = order.ID
			if err != nil {
				more["error"] = err.Error()
			}
			say(more)
		}
		switch order.Do {
		case "open":
			now, err = open(shapes, order.Socket)
			answer(map[string]any{}, err)
		case "close":
			if now != nil {
				_ = now.socket.Close()
			}
			now = nil
			answer(map[string]any{}, nil)
		case "ask":
			if now == nil {
				answer(map[string]any{}, fmt.Errorf("closed"))
				continue
			}
			go func(l *link) {
				reply, err := l.ask(order.Message)
				answer(map[string]any{"reply": reply}, err)
			}(now)
		default:
			answer(map[string]any{}, fmt.Errorf("the stand-in for the app can't do %q", order.Do))
		}
	}
}
