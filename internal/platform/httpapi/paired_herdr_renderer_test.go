package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

// The viewer connects directly to the public realtime WebSocket handler.
// A private Unix socket replaces the native key vault and allows this test
// to drop its own isolated host connection. It never transports PTY data.
func runPairedRenderer(t *testing.T, checkout string, api backgroundFixture, session testkit.BoundSession, host *RealtimeClient, control io.Writer, project string) {
	t.Helper()
	ticket := api.request(session, http.MethodPost, "/realtime/tickets", map[string]any{}, http.StatusCreated)["ticket"].(string)
	dir, err := os.MkdirTemp("/tmp", "misty-viewer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "fixture.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /bootstrap", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"api": api.base, "ticket": ticket, "account": session.UserID, "folder": project, "machine": hostTestLaptop, "viewer": hostTestPhone})
	})
	mux.HandleFunc("POST /auth_host_proof", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ APIBase, RequestID, TargetDeviceID, Op, Args string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil ||
			req.APIBase != api.base || req.TargetDeviceID != hostTestLaptop || !hostIDPattern.MatchString(req.RequestID) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch req.Op {
		case "terminal.list", "terminal.open", "terminal.attach", "terminal.input", "terminal.resize":
		default:
			w.WriteHeader(http.StatusForbidden)
			return
		}
		proof := session.Key.HostProof(security.HostRequest{RequestID: req.RequestID, Target: req.TargetDeviceID, Op: req.Op, Args: []byte(req.Args)})
		_ = json.NewEncoder(w).Encode(proof)
	})
	mux.HandleFunc("POST /disconnect", func(w http.ResponseWriter, r *http.Request) {
		if err := host.conn.Close(); err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(true)
	})
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		if _, err := fmt.Fprintln(control, "revoke"); err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(true)
	})
	helper := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go func() { _ = helper.Serve(listener) }()
	defer helper.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "node_modules/vitest/vitest.mjs", "run", "--config", ".config/vitest.config.ts",
		"src/features/agents/context-panel/terminal/PairedRelay.test.tsx")
	cmd.Dir = checkout
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "PATH=" + os.Getenv("PATH"), "NO_PROXY=*", "MISTY_RENDERER_FIXTURE=" + path}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("renderer test failed: %v", err)
	}
}
