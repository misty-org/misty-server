package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

var hostRequestTTL = 60 * time.Second

const (
	hostArgsLimit            = 12 << 10
	hostAskedPerConnection   = 64
	hostStreamsPerConnection = 32
	hostRequestBurst         = 20
	hostRequestRefill        = 200.0 / 60
	hostFileRequestBurst     = 100
	hostFileRequestRefill    = 20
	// A file near the largest size takes about 300 parts, and they are sent as fast as this allows.
	hostProjectRequestBurst  = 240
	hostProjectRequestRefill = 40
	hostStreamBurst          = 1 << 20
	hostStreamRefill         = 512 << 10
	hostErrorMessageLimit    = 500
)

var (
	hostIDPattern        = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	hostErrorCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	// The Files of the app on that computer answers everything under this name, and checks each one itself.
	hostFilesOpPattern = regexp.MustCompile(`^files\.[a-z][a-z_]{0,39}$`)
	// What the Editor does in a project on another computer. The computer decides which folders are open to it.
	hostProjectOps = map[string]bool{
		"project.folders": true, "project.part": true, "project.call": true, "project.subscribe": true,
		"project.lsp.status": true, "project.lsp.start": true, "project.lsp.send": true, "project.lsp.stop": true, "project.lsp.install": true,
	}
	hostPlatforms    = map[string]bool{"macos": true, "windows": true, "linux": true}
	hostTwoFactorOps = map[string]bool{
		"terminal.list": true, "terminal.open": true, "terminal.attach": true,
		"terminal.input": true, "terminal.resize": true, "terminal.close": true,
		"folder.list": true, "folder.read": true, "turn.steer": true,
		"context.handoff.offer": true, "context.handoff.chunk": true, "context.handoff.ack": true,
		"projection.sync":   true,
		"environment.apply": true, "remote.turn.start": true, "remote.turn.answer": true, "changes.get": true,
		"bot.delegation.dispatch": true, "bot.delegation.event": true, "bot.delegation.answer": true, "bot.delegation.cancel": true,
		"bot.schedule.upsert": true, "bot.schedule.set_enabled": true, "bot.schedule.delete": true, "bot.schedule.run": true, "bot.folder.set": true,
		"agents.list": true, "agents.options": true, "agents.commands": true, "agents.speed": true, "workspace.terminal": true, "workspace.files.find": true,
		"workspace.files.list": true, "workspace.files.read": true, "workspace.files.save": true, "workspace.files.search": true,
		"workspace.files.change": true,
		"app.wait":               true, "git.changes": true, "git.diff": true, "git.commits": true, "git.stage": true, "git.discard": true,
		"git.commit": true, "git.push": true, "git.pull": true, "git.conflict": true, "git.conflict.resolve": true,
		"git.branches": true, "git.switch": true,
		"workspaces.list": true, "workspaces.folders": true, "workspaces.add": true, "workspaces.clone": true,
		"workspaces.worktree": true, "workspaces.worktree.defaults": true, "workspaces.setup": true, "workspaces.change": true,
		"extensions.list": true, "extensions.change": true, "extensions.repo.scan": true, "extensions.repo.save": true, "extensions.repo.remove": true, "usage.limits": true, "usage.history": true,
		"computer.settings": true, "computer.settings.change": true, "computer.agents": true, "computer.permissions": true, "computer.permissions.forget": true, "computer.log": true, "computer.access.off": true,
		"pulls.list": true, "pulls.get": true, "pulls.create": true, "pulls.comment": true, "pulls.review": true,
		"pulls.change": true, "pulls.merge": true, "pulls.merge.options": true, "pulls.checkout": true,
		"pulls.threads": true, "pulls.thread": true,
		"pulls.reviewers": true, "pulls.reviewer": true, "pulls.check": true, "pulls.check.rerun": true, "issues.list": true,
		"issues.get": true, "issues.templates": true, "issues.create": true, "issues.comment": true, "issues.comment.change": true,
		"issues.state": true, "issues.reactions": true, "issues.react": true, "items.details": true, "items.update": true,
		"items.fields": true, "items.field": true,
	}
	hostOps = map[string]bool{
		"status.get": true, "host.subscribe": true, "runs.list": true,
		"approval.answer": true, "turn.steer": true, "turn.stop": true,
		"terminal.list": true, "terminal.open": true, "terminal.attach": true, "terminal.input": true,
		"terminal.resize": true, "terminal.close": true, "folder.list": true, "folder.read": true,
		"changes.get": true, "usage.get": true,
		"context.handoff.offer": true, "context.handoff.chunk": true, "context.handoff.ack": true,
		"projection.sync": true,
		"providers.probe": true, "environment.get": true, "environment.apply": true,
		"remote.turn.start": true, "remote.turn.answer": true, "bot.state.get": true,
		"bot.delegation.dispatch": true, "bot.delegation.event": true, "bot.delegation.answer": true, "bot.delegation.cancel": true,
		"bot.schedule.upsert": true, "bot.schedule.set_enabled": true, "bot.schedule.delete": true, "bot.schedule.run": true, "bot.folder.set": true,
		"agents.list": true, "agents.options": true, "agents.commands": true, "agents.speed": true, "workspace.terminal": true, "workspace.files.find": true,
		"workspace.files.list": true, "workspace.files.read": true, "workspace.files.save": true, "workspace.files.search": true,
		"workspace.files.change": true,
		"app.wait":               true, "git.changes": true, "git.diff": true, "git.commits": true, "git.stage": true, "git.discard": true,
		"git.commit": true, "git.push": true, "git.pull": true, "git.conflict": true, "git.conflict.resolve": true,
		"git.branches": true, "git.switch": true,
		"workspaces.list": true, "workspaces.folders": true, "workspaces.add": true, "workspaces.clone": true,
		"workspaces.worktree": true, "workspaces.worktree.defaults": true, "workspaces.setup": true, "workspaces.change": true,
		"extensions.list": true, "extensions.change": true, "extensions.repo.scan": true, "extensions.repo.save": true, "extensions.repo.remove": true, "usage.limits": true, "usage.history": true,
		"computer.settings": true, "computer.settings.change": true, "computer.agents": true, "computer.permissions": true, "computer.permissions.forget": true, "computer.log": true, "computer.access.off": true,
		"pulls.list": true, "pulls.get": true, "pulls.create": true, "pulls.comment": true, "pulls.review": true,
		"pulls.change": true, "pulls.merge": true, "pulls.merge.options": true, "pulls.checkout": true,
		"pulls.threads": true, "pulls.thread": true,
		"pulls.reviewers": true, "pulls.reviewer": true, "pulls.check": true, "pulls.check.rerun": true, "issues.list": true,
		"issues.get": true, "issues.templates": true, "issues.create": true, "issues.comment": true, "issues.comment.change": true,
		"issues.state": true, "issues.reactions": true, "issues.react": true, "items.details": true, "items.update": true,
		"items.fields": true, "items.field": true,
	}
)

// hostOpAllowed tells whether the server passes op on. Every operation on the owner's files is passed on, and the
// computer decides which of them another device may use.
func hostOpAllowed(op string) bool {
	return hostOps[op] || hostProjectOps[op] || hostFilesOpPattern.MatchString(op)
}

func hostOpNeedsTwoFactor(op string) bool {
	return hostTwoFactorOps[op] || hostProjectOps[op] || hostFilesOpPattern.MatchString(op)
}

type hostFrame struct {
	Type          string          `json:"type"`
	RequestID     string          `json:"request_id"`
	Target        string          `json:"target_device_id"`
	Op            string          `json:"op"`
	Args          json.RawMessage `json:"args"`
	Proof         string          `json:"proof"`
	OK            *bool           `json:"ok"`
	Result        json.RawMessage `json:"result"`
	Error         *hostError      `json:"error"`
	StreamID      string          `json:"stream_id"`
	Seq           *uint64         `json:"seq"`
	Data          json.RawMessage `json:"data"`
	Reason        string          `json:"reason"`
	Name          string          `json:"name"`
	Platform      string          `json:"platform"`
	RemoteControl *bool           `json:"remote_control"`
	// What the computer can run. Left out when nothing changed.
	Capabilities json.RawMessage `json:"capabilities"`
}

type hostError struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

func (s *RealtimeService) handleHostMessage(client *RealtimeClient, payload []byte) bool {
	if !bytes.Contains(payload, []byte(`"host.`)) {
		return false
	}
	var frame hostFrame
	if json.Unmarshal(payload, &frame) != nil || !strings.HasPrefix(frame.Type, "host.") {
		return false
	}
	switch frame.Type {
	case "host.hello":
		s.hostHello(client, frame)
	case "host.request":
		s.hostRequest(client, frame)
	case "host.answer":
		s.hostAnswer(client, frame)
	case "host.stream":
		s.hostStream(client, frame)
	case "host.stream_close":
		s.hostStreamClose(client, frame)
	}
	return true
}

func (s *RealtimeService) isHostConnection(client *RealtimeClient) bool {
	s.Mu.RLock()
	defer s.Mu.RUnlock()
	return client.host && client.presenceRole == db.PresenceHost && client.DeviceID != ""
}

func (s *RealtimeService) hostHello(client *RealtimeClient, frame hostFrame) {
	if !s.isHostConnection(client) || s.database == nil {
		return
	}
	s.Mu.RLock()
	deviceID := client.DeviceID
	s.Mu.RUnlock()
	platform := strings.ToLower(strings.TrimSpace(frame.Platform))
	if !hostPlatforms[platform] || frame.RemoteControl == nil {
		s.refuseDevice(client, deviceID, db.ErrSpaceInvalid)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.database.HelloAccountDevice(ctx, client.UserID, client.SessionID, db.AccountDevice{
		ID: deviceID, Name: strings.TrimSpace(frame.Name), Platform: platform, Capabilities: frame.Capabilities,
	}); err != nil {
		s.refuseDevice(client, deviceID, err)
		return
	}
	stored, err := s.database.SetDeviceRemoteControl(ctx, client.UserID, deviceID, *frame.RemoteControl)
	if err != nil {
		s.refuseDevice(client, deviceID, err)
		return
	}
	on, remote := true, stored.RemoteControl
	_ = s.routeHost(hostRoute{Kind: hostRoutePresence, User: client.UserID, Device: deviceID, Online: &on, RemoteControl: &remote})
}

func (s *RealtimeService) refuseHostRequest(client *RealtimeClient, requestID, code string) {
	refusal := hostError{Code: code}
	if code == "rate_limited" {
		refusal.Message = "Too many requests at once. Try again in a moment."
	}
	out, err := json.Marshal(map[string]any{"type": "host.answer", "request_id": requestID, "ok": false,
		"error": refusal})
	if err == nil {
		s.deliver(client, out)
	}
}

func (s *RealtimeService) hostUnavailable(client *RealtimeClient, requestID, reason string) {
	out, err := json.Marshal(map[string]any{"type": "host.unavailable", "request_id": requestID, "reason": reason})
	if err == nil {
		s.deliver(client, out)
	}
}

// relayJSON leaves <, > and & as they are. json.Marshal makes six characters of each, and arguments within their
// limit could then be too large to pass on.
func relayJSON(value any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(value)
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), err
}

func hostArgs(raw json.RawMessage) ([]byte, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}"), true
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil || compact.Len() > hostArgsLimit || compact.Bytes()[0] != '{' {
		return nil, false
	}
	return compact.Bytes(), true
}

func (s *RealtimeService) hostRequest(client *RealtimeClient, frame hostFrame) {
	if !hostIDPattern.MatchString(frame.RequestID) {
		return
	}
	s.Mu.RLock()
	fromDevice, isHost := client.DeviceID, client.host
	s.Mu.RUnlock()
	if isHost {
		s.refuseHostRequest(client, frame.RequestID, "invalid")
		return
	}
	if !s.hosts.allowRequest(client.SessionID, frame.Op) {
		s.refuseHostRequest(client, frame.RequestID, "rate_limited")
		return
	}
	if fromDevice == "" {
		s.refuseHostRequest(client, frame.RequestID, "no_device")
		return
	}
	if !hostOpAllowed(frame.Op) {
		s.refuseHostRequest(client, frame.RequestID, "op_not_allowed")
		return
	}
	args, ok := hostArgs(frame.Args)
	target := strings.ToLower(strings.TrimSpace(frame.Target))
	if !ok || !db.ValidDeviceID(target) {
		s.refuseHostRequest(client, frame.RequestID, "invalid")
		return
	}
	if _, err := security.VerifyHostProof(frame.Proof, security.HostRequest{RequestID: frame.RequestID, Target: target,
		Op: frame.Op, Args: args}, client.jkt, time.Now(), s.hosts.replay); err != nil {
		s.refuseHostRequest(client, frame.RequestID, "invalid_proof")
		return
	}
	if code := s.hosts.ask(client.ConnectionID, frame.RequestID, s.hostTimedOut); code != "" {
		s.refuseHostRequest(client, frame.RequestID, code)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	twoFactorVerified := fromDevice == target
	if fromDevice != target && hostOpNeedsTwoFactor(frame.Op) && s.hosts.secondFactor != nil {
		on, err := s.hosts.secondFactor(ctx, client.UserID)
		if err != nil {
			s.hosts.forgetAsked(client.ConnectionID, frame.RequestID)
			s.refuseHostRequest(client, frame.RequestID, "internal_error")
			return
		}
		if !on {
			s.hosts.forgetAsked(client.ConnectionID, frame.RequestID)
			s.refuseHostRequest(client, frame.RequestID, "two_factor_required")
			return
		}
		twoFactorVerified = true
	}
	found, err := s.hosts.target(ctx, client.UserID, target)
	if err != nil {
		log.Printf("finding the host of device %s for user %s: %v", target, client.UserID, err)
		s.hosts.forgetAsked(client.ConnectionID, frame.RequestID)
		s.refuseHostRequest(client, frame.RequestID, "internal_error")
		return
	}
	reason := ""
	switch {
	case !found.Known:
		s.hosts.forgetAsked(client.ConnectionID, frame.RequestID)
		s.refuseHostRequest(client, frame.RequestID, "unknown_device")
		return
	case !found.RemoteControl && fromDevice != target:
		reason = "off"
	}
	hostConnection := ""
	if reason == "" {
		hostConnection = s.liveHostConnection(found.Connections)
		if hostConnection == "" {
			reason = "asleep"
		}
	}
	if reason != "" {
		s.hosts.forgetAsked(client.ConnectionID, frame.RequestID)
		s.hostUnavailable(client, frame.RequestID, reason)
		return
	}
	forwarded, err := relayJSON(map[string]any{
		"type": "host.request", "request_id": frame.RequestID, "from_device_id": fromDevice,
		"from_session_id": client.SessionID, "from_jkt": client.jkt, "op": frame.Op,
		"args": json.RawMessage(args), "proof": strings.TrimSpace(frame.Proof), "sent_at": time.Now().UTC().Format(time.RFC3339Nano),
		"two_factor_verified": twoFactorVerified,
	})
	if err == nil {
		err = s.routeHost(hostRoute{Kind: hostRouteAsk, To: hostConnection, From: client.ConnectionID, ID: frame.RequestID, Frame: forwarded})
	}
	if err != nil {
		s.hosts.forgetAsked(client.ConnectionID, frame.RequestID)
		code := "internal_error"
		if errors.Is(err, db.ErrHostControlTooLarge) {
			code = "too_large"
		}
		s.refuseHostRequest(client, frame.RequestID, code)
	}
}

func (s *RealtimeService) liveHostConnection(connections []string) string {
	for _, connection := range connections {
		if db.ConnectionInstance(connection) != s.instanceID {
			return connection
		}
		s.Mu.RLock()
		holder := s.connections[connection]
		live := holder != nil && holder.host
		s.Mu.RUnlock()
		if live {
			return connection
		}
		go s.leaveStalePresence(connection)
	}
	return ""
}

func (s *RealtimeService) hostTimedOut(connectionID, requestID string) {
	s.Mu.RLock()
	client := s.connections[connectionID]
	s.Mu.RUnlock()
	if client != nil {
		s.refuseHostRequest(client, requestID, "timeout")
	}
}

func validHostError(failure *hostError) bool {
	return failure != nil && hostErrorCodePattern.MatchString(failure.Code) && len([]rune(failure.Message)) <= hostErrorMessageLimit
}

func (s *RealtimeService) hostAnswer(client *RealtimeClient, frame hostFrame) {
	if !s.isHostConnection(client) || !hostIDPattern.MatchString(frame.RequestID) {
		return
	}
	requester := s.hosts.takeGiven(client.ConnectionID, frame.RequestID)
	if requester == "" {
		return
	}
	answer := map[string]any{"type": "host.answer", "request_id": frame.RequestID}
	valid := frame.OK != nil
	if valid && *frame.OK {
		answer["ok"] = true
		if len(frame.Result) > 0 {
			valid = json.Valid(frame.Result)
			answer["result"] = frame.Result
		}
		if frame.StreamID != "" {
			valid = valid && hostIDPattern.MatchString(frame.StreamID)
			answer["stream_id"] = frame.StreamID
		}
	} else if valid {
		valid = validHostError(frame.Error) && frame.StreamID == ""
		answer["ok"] = false
		answer["error"] = frame.Error
	}
	if !valid {
		answer = map[string]any{"type": "host.answer", "request_id": frame.RequestID, "ok": false, "error": hostError{Code: "invalid_answer"}}
	}
	stream, _ := answer["stream_id"].(string)
	if stream != "" && !s.hosts.openWriter(client.ConnectionID, stream, requester) {
		answer = map[string]any{"type": "host.answer", "request_id": frame.RequestID, "ok": false, "error": hostError{Code: "too_many_streams"}}
		s.closeStreamOnHost(client, stream, "refused")
		stream = ""
	}
	out, err := json.Marshal(answer)
	if err == nil {
		err = s.routeHost(hostRoute{Kind: hostRouteAnswer, To: requester, From: client.ConnectionID, ID: frame.RequestID, Frame: out})
	}
	if err == nil {
		return
	}
	if stream != "" {
		s.hosts.closeWriter(client.ConnectionID, stream)
		s.closeStreamOnHost(client, stream, "too_large")
	}
	failed, _ := json.Marshal(map[string]any{"type": "host.answer", "request_id": frame.RequestID, "ok": false,
		"error": hostError{Code: "too_large"}})
	_ = s.routeHost(hostRoute{Kind: hostRouteAnswer, To: requester, From: client.ConnectionID, ID: frame.RequestID, Frame: failed})
}

func (s *RealtimeService) closeStreamOnHost(client *RealtimeClient, streamID, reason string) {
	out, err := json.Marshal(map[string]any{"type": "host.stream_close", "stream_id": streamID, "reason": reason})
	if err == nil {
		s.deliver(client, out)
	}
}

func hostStreamClosed(streamID, reason string) []byte {
	out, _ := json.Marshal(map[string]any{"type": "host.stream_close", "stream_id": streamID, "reason": reason})
	return out
}

func (s *RealtimeService) hostStream(client *RealtimeClient, frame hostFrame) {
	if !s.isHostConnection(client) || !hostIDPattern.MatchString(frame.StreamID) {
		return
	}
	requester := s.hosts.writer(client.ConnectionID, frame.StreamID)
	if requester == "" {
		s.closeStreamOnHost(client, frame.StreamID, "gone")
		return
	}
	reason := ""
	if frame.Seq == nil || len(frame.Data) == 0 || !json.Valid(frame.Data) {
		reason = "invalid"
	} else if !s.hosts.allowStreamBytes(client.ConnectionID, len(frame.Data)) {
		reason = "too_fast"
	}
	if reason == "" {
		out, err := json.Marshal(map[string]any{"type": "host.stream", "stream_id": frame.StreamID, "seq": *frame.Seq,
			"data": frame.Data})
		if err == nil {
			err = s.routeHost(hostRoute{Kind: hostRouteStream, To: requester, From: client.ConnectionID, ID: frame.StreamID, Frame: out})
		}
		if err == nil {
			return
		}
		reason = "too_large"
	}
	s.hosts.closeWriter(client.ConnectionID, frame.StreamID)
	s.closeStreamOnHost(client, frame.StreamID, reason)
	_ = s.routeHost(hostRoute{Kind: hostRouteClosed, To: requester, From: client.ConnectionID, ID: frame.StreamID,
		Frame: hostStreamClosed(frame.StreamID, reason)})
}

func (s *RealtimeService) hostStreamClose(client *RealtimeClient, frame hostFrame) {
	if !hostIDPattern.MatchString(frame.StreamID) {
		return
	}
	if s.isHostConnection(client) {
		requester := s.hosts.closeWriter(client.ConnectionID, frame.StreamID)
		if requester != "" {
			_ = s.routeHost(hostRoute{Kind: hostRouteClosed, To: requester, From: client.ConnectionID, ID: frame.StreamID,
				Frame: hostStreamClosed(frame.StreamID, "closed")})
		}
		return
	}
	host := s.hosts.closeReader(client.ConnectionID, frame.StreamID)
	if host != "" {
		_ = s.routeHost(hostRoute{Kind: hostRouteClose, To: host, From: client.ConnectionID, ID: frame.StreamID,
			Frame: hostStreamClosed(frame.StreamID, "closed")})
	}
}
