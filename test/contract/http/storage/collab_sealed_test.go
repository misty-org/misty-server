package storage

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func roomSealed(epoch byte, body string) []byte { return sealedPart("MSY1", epoch, body) }

type sealedConn struct {
	t    *testing.T
	conn *websocket.Conn
	seen []map[string]any
}

func openSealed(t *testing.T, server *httptest.Server, p *apitest.Person, space, project, artifactID string) (*sealedConn, map[string]any) {
	t.Helper()
	conn := dialRoom(t, server, accessToken(t, p))
	opened := openRoom(t, conn, map[string]any{"space": space, "key": "sealed:" + artifactID,
		"options": map[string]any{"file": artifactID, "project": project, "sealed": true}})
	return &sealedConn{t: t, conn: conn}, opened
}

func (c *sealedConn) send(message map[string]any) {
	c.t.Helper()
	raw, _ := json.Marshal(message)
	if err := c.conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		c.t.Fatal(err)
	}
}

func (c *sealedConn) until(kind string) map[string]any {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		frame, data, err := c.conn.ReadMessage()
		if err != nil {
			c.t.Fatalf("waiting for %s: %v (seen %v)", kind, err, c.seen)
		}
		if frame != websocket.TextMessage {
			c.t.Fatalf("a sealed room sent a binary frame while waiting for %s", kind)
		}
		message := map[string]any{}
		if json.Unmarshal(data, &message) != nil {
			c.t.Fatalf("an unreadable frame: %s", data)
		}
		c.seen = append(c.seen, message)
		if message["type"] == kind {
			return message
		}
	}
}

func (c *sealedConn) closedWith(code int) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		_, data, err := c.conn.ReadMessage()
		if err == nil {
			message := map[string]any{}
			if json.Unmarshal(data, &message) == nil && (message["type"] == "opened" || message["type"] == "sealed_update" || message["type"] == "sealed_snapshot") {
				c.t.Fatalf("a refused connection was sent %v", message)
			}
			continue
		}
		var closed *websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != code {
			c.t.Fatalf("closed with %v, want %d", err, code)
		}
		return
	}
}

func sealedBytes(t *testing.T, value any) []byte {
	t.Helper()
	text, _ := value.(string)
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatalf("not base64: %v", value)
	}
	return raw
}

func refusedOpen(t *testing.T, server *httptest.Server, p *apitest.Person, space, project, artifactID string) *sealedConn {
	t.Helper()
	conn := dialRoom(t, server, accessToken(t, p))
	raw, _ := json.Marshal(map[string]any{"type": "open", "v": 1, "space": space, "key": "sealed:" + artifactID,
		"options": map[string]any{"file": artifactID, "project": project, "sealed": true}})
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
	return &sealedConn{t: t, conn: conn}
}

func TestASealedRoomRelaysAndKeepsSealedUpdatesByteForByteForTheProjectsMembersOnly(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, ben, eve, zed := s.Person("ana"), s.Person("ben"), s.Person("eve"), s.Person("zed")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	ana.Invite(space, eve)
	project := spaceProject(t, ana, space)
	shareProject(t, ana, space, ben)
	created := createArtifact(t, ana, space, "notes.md", sealed(0, "first words"))

	writer, opened := openSealed(t, server, ana, space, project, created.ID)
	options, _ := opened["options"].(map[string]any)
	if opened["role"] != "edit" || options["sealed"] != true || options["project"] != project || opened["conn"] == "" {
		t.Fatalf("opened %v", opened)
	}
	writer.until("sealed_synced")
	if said := writer.until("sealed_writer"); said["writer"] != true {
		t.Fatalf("the first editor isn't the writer: %v", said)
	}
	reader, _ := openSealed(t, server, ben, space, project, created.ID)
	reader.until("sealed_synced")
	if said := reader.until("sealed_writer"); said["writer"] == true || said["has_writer"] != true {
		t.Fatalf("the second member was told %v", said)
	}

	first := roomSealed(0, "\x00\x01 an opaque Yjs update \xff")
	writer.send(map[string]any{"type": "sealed_update", "sealed": first})
	ack := writer.until("sealed_ack")
	relayed := reader.until("sealed_update")
	if !bytes.Equal(sealedBytes(t, relayed["sealed"]), first) || relayed["id"] != ack["id"] {
		t.Fatalf("relayed %v for ack %v", relayed, ack)
	}
	awareness := roomSealed(0, "where ana's caret is")
	writer.send(map[string]any{"type": "sealed_awareness", "sealed": awareness})
	if got := reader.until("sealed_awareness"); !bytes.Equal(sealedBytes(t, got["sealed"]), awareness) || got["conn"] != opened["conn"] {
		t.Fatalf("relayed awareness %v", got)
	}

	late, _ := openSealed(t, server, ana, space, project, created.ID)
	batch := late.until("sealed_updates")
	updates, _ := batch["updates"].([]any)
	if len(updates) != 1 {
		t.Fatalf("a late joiner got %v", batch)
	}
	kept, _ := updates[0].(map[string]any)
	if !bytes.Equal(sealedBytes(t, kept["sealed"]), first) {
		t.Fatalf("the kept update changed: %v", kept)
	}
	late.until("sealed_synced")
	if got := late.until("sealed_awareness"); !bytes.Equal(sealedBytes(t, got["sealed"]), awareness) {
		t.Fatalf("a late joiner's awareness %v", got)
	}
	snapshot := roomSealed(0, "the whole document, sealed")
	writer.send(map[string]any{"type": "sealed_snapshot", "covers": ack["id"], "sealed": snapshot})
	writer.until("sealed_snapshot_saved")
	closeRoom(late.conn)
	again, _ := openSealed(t, server, ben, space, project, created.ID)
	if got := again.until("sealed_snapshot"); !bytes.Equal(sealedBytes(t, got["sealed"]), snapshot) || got["covers"] != ack["id"] {
		t.Fatalf("the kept snapshot %v", got)
	}
	again.until("sealed_synced")
	for _, seen := range again.seen {
		if seen["type"] == "sealed_updates" {
			t.Fatalf("updates the snapshot covers were sent again: %v", seen)
		}
	}
	closeRoom(again.conn)

	refusedOpen(t, server, eve, space, project, created.ID).closedWith(wire.CloseForbidden)
	refusedOpen(t, server, zed, space, project, created.ID).closedWith(wire.CloseForbidden)
	plain := dialRoom(t, server, accessToken(t, ana))
	raw, _ := json.Marshal(map[string]any{"type": "open", "v": 1, "space": space, "key": "plain:" + created.ID,
		"options": map[string]any{"file": created.ID}})
	if err := plain.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatal(err)
	}
	(&sealedConn{t: t, conn: plain}).closedWith(wire.CloseForbidden)
	if got := collabCall(service, http.MethodGet, roomPath(space, "sealed:"+created.ID), accessToken(t, ana), "", nil); got.Code != http.StatusForbidden {
		t.Fatalf("reading a sealed room over HTTP = %d %s", got.Code, got.Body.String())
	}

	writer.send(map[string]any{"type": "sealed_update", "sealed": []byte("an update nobody sealed")})
	writer.closedWith(wire.CloseBadFrame)
	if got := readArtifact(ana, space, created.ID); got.VersionCount != 1 {
		t.Fatalf("the room saved a version itself: %+v", got)
	}
}

func TestASealedRoomRefusesUpdatesUnderAKeyTheProjectNoLongerTakes(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	project := spaceProject(t, ana, space)
	shareProject(t, ana, space, ben)
	created := createArtifact(t, ana, space, "notes.md", sealed(0, "first words"))

	writer, _ := openSealed(t, server, ana, space, project, created.ID)
	writer.until("sealed_synced")
	reader, _ := openSealed(t, server, ben, space, project, created.ID)
	reader.until("sealed_synced")

	writer.send(map[string]any{"type": "sealed_update", "sealed": roomSealed(5, "under a key nobody has yet")})
	if refused := writer.until("error"); refused["code"] != "epoch_refused" {
		t.Fatalf("a future key = %v", refused)
	}

	ana.Do(http.MethodDelete, "/v1/spaces/"+space+"/projects/"+project+"/members/"+ben.ID, nil, device()).Want(http.StatusNoContent)
	signal, _ := json.Marshal(map[string]string{"type": "collab.access_changed", "space_id": space})
	service.Rooms.Control(signal)
	reader.closedWith(wire.CloseAccessChanged)
	refusedOpen(t, server, ben, space, project, created.ID).closedWith(wire.CloseForbidden)

	writer.send(map[string]any{"type": "sealed_update", "sealed": roomSealed(0, "under the key ben still holds")})
	if refused := writer.until("error"); refused["code"] != "epoch_refused" {
		t.Fatalf("an old key after the removal = %v", refused)
	}
	writer.send(map[string]any{"type": "sealed_snapshot", "covers": 0, "sealed": roomSealed(0, "an old snapshot")})
	if refused := writer.until("error"); refused["code"] != "epoch_refused" {
		t.Fatalf("an old snapshot after the removal = %v", refused)
	}
	late, _ := openSealed(t, server, ana, space, project, created.ID)
	late.until("sealed_synced")
	for _, seen := range late.seen {
		if seen["type"] == "sealed_updates" || seen["type"] == "sealed_snapshot" {
			t.Fatalf("a refused update was kept: %v", seen)
		}
	}
}
