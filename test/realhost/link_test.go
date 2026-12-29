package realhost

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// appLink is Misty's app for the background program: a program beside it that sends what the test says.
type appLink struct {
	t      *testing.T
	in     io.WriteCloser
	mu     sync.Mutex
	next   int
	waits  map[int]chan linkLine
	ready  chan struct{}
	answer func(ask map[string]any) (any, error)
	asked  []map[string]any
	// ended says how the last turn of each engine's session went.
	ended map[string]string
	open  bool
}

type linkLine struct {
	ID    int             `json:"id"`
	Ready bool            `json:"ready"`
	Reply json.RawMessage `json:"reply"`
	Error string          `json:"error"`
	Event json.RawMessage `json:"event"`
}

func startLink(t *testing.T, program string, env []string) *appLink {
	t.Helper()
	command := exec.Command(program, "--ignored", "--exact", "app_link", "--nocapture")
	command.Stderr, command.Env = os.Stderr, env
	in, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	l := &appLink{t: t, in: in, waits: map[int]chan linkLine{}, ready: make(chan struct{}), ended: map[string]string{},
		answer: func(map[string]any) (any, error) { return nil, fmt.Errorf("the test didn't expect this") }}
	go l.listen(out)
	t.Cleanup(func() {
		_ = in.Close()
		_ = command.Wait()
	})
	select {
	case <-l.ready:
	case <-time.After(20 * time.Second):
		t.Fatal("the stand-in for the app never started")
	}
	return l
}

func (l *appLink) listen(out io.Reader) {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 32<<20)
	for lines.Scan() {
		text, ok := strings.CutPrefix(lines.Text(), "APP ")
		if !ok {
			continue
		}
		var line linkLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			continue
		}
		switch {
		case line.Ready:
			close(l.ready)
		case line.Event != nil:
			l.heard(line.Event)
		default:
			l.mu.Lock()
			wait := l.waits[line.ID]
			delete(l.waits, line.ID)
			l.mu.Unlock()
			if wait != nil {
				wait <- line
			}
		}
	}
}

func (l *appLink) heard(raw json.RawMessage) {
	var event struct {
		AppCall *struct {
			ID  string `json:"id"`
			Ask string `json:"ask"`
		}
		EngineOutput *struct {
			Session string `json:"session"`
			Output  string `json:"output"`
		}
	}
	if json.Unmarshal(raw, &event) != nil {
		return
	}
	if event.EngineOutput != nil {
		var output struct {
			Data struct {
				Outcome string `json:"outcome"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(event.EngineOutput.Output), &output)
		l.mu.Lock()
		l.ended[event.EngineOutput.Session] = output.Data.Outcome
		l.mu.Unlock()
	}
	if event.AppCall == nil {
		return
	}
	ask := map[string]any{}
	_ = json.Unmarshal([]byte(event.AppCall.Ask), &ask)
	l.mu.Lock()
	l.asked = append(l.asked, ask)
	answer := l.answer
	l.mu.Unlock()
	go func() {
		result, err := answer(ask)
		out := map[string]any{}
		if err != nil {
			out["Err"] = err.Error()
		} else {
			text, _ := json.Marshal(result)
			out["Ok"] = string(text)
		}
		_, _ = l.ask(map[string]any{"AppCallAnswer": map[string]any{"id": event.AppCall.ID, "result": out}})
	}()
}

func (l *appLink) order(order map[string]any) linkLine {
	l.mu.Lock()
	l.next++
	id, wait := l.next, make(chan linkLine, 1)
	l.waits[id] = wait
	order["id"] = id
	raw, err := json.Marshal(order)
	if err == nil {
		_, err = l.in.Write(append(raw, '\n'))
	}
	l.mu.Unlock()
	if err != nil {
		return linkLine{Error: err.Error()}
	}
	select {
	case line := <-wait:
		return line
	case <-time.After(70 * time.Second):
		return linkLine{Error: "no answer from the stand-in for the app"}
	}
}

func (l *appLink) connect(socket string) {
	l.t.Helper()
	if line := l.order(map[string]any{"do": "open", "socket": socket}); line.Error != "" {
		l.t.Fatalf("Misty's app couldn't reach the background program: %s", line.Error)
	}
	l.open = true
}

func (l *appLink) close() {
	l.order(map[string]any{"do": "close"})
	l.open = false
}

func (l *appLink) ask(message any) (json.RawMessage, error) {
	line := l.order(map[string]any{"do": "ask", "message": message})
	if line.Error != "" {
		return nil, fmt.Errorf("%s", line.Error)
	}
	return line.Reply, nil
}

func (l *appLink) must(message any) json.RawMessage {
	l.t.Helper()
	reply, err := l.ask(message)
	if err != nil {
		l.t.Fatalf("%v: %v", message, err)
	}
	return reply
}

// json asks for something the background program answers as JSON text.
func (l *appLink) json(message any, into any) {
	l.t.Helper()
	var reply struct{ JSON string }
	raw := l.must(message)
	if err := json.Unmarshal(raw, &reply); err != nil {
		l.t.Fatalf("%v answered %s", message, raw)
	}
	if err := json.Unmarshal([]byte(reply.JSON), into); err != nil {
		l.t.Fatalf("%v answered %s: %v", message, reply.JSON, err)
	}
}

func (l *appLink) answers(answer func(map[string]any) (any, error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answer = answer
}
