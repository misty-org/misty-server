package storage

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/misty-org/misty-server/internal/collab/wire"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func refusedFileRoom(t *testing.T, server *httptest.Server, p *apitest.Person, space, key string, options map[string]any, want int) {
	t.Helper()
	conn := dialRoom(t, server, accessToken(t, p))
	if code, _ := refusedRoom(t, conn, map[string]any{"space": space, "key": key, "options": options}); code != want {
		t.Fatalf("the refused file room closed with %d, want %d", code, want)
	}
}

func TestAPlainFileRoomOverAnArtifactOpensOnlyForWhoeverCanReadIt(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	content := []byte("first words")
	created := createArtifact(t, ana, space, "notes.md", content)
	key := "file:" + created.ID
	conn := dialRoom(t, server, accessToken(t, ana))
	opened := openRoom(t, conn, map[string]any{"space": space, "key": key, "options": map[string]any{"file": created.ID}})
	if roomOptions, _ := opened["options"].(map[string]any); opened["role"] != "edit" || roomOptions["file"] != created.ID || roomOptions["sealed"] == true {
		t.Fatalf("the maker opened %v", opened)
	}
	closeRoom(conn)

	refusedFileRoom(t, server, eve, space, key, map[string]any{"file": created.ID}, wire.CloseForbidden)

	read := readArtifact(ana, space, created.ID)
	if read.VersionCount != 1 || read.CurrentVersion != 1 {
		t.Fatalf("the room saved a version of the artifact itself: %+v", read)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, content) {
		t.Fatalf("the artifact reads %q", got)
	}
}

func TestAFileRoomIsTheSpacesAndNoRoomIsSealed(t *testing.T) {
	s := apitest.Start(t)
	service := startCollab(t, s)
	server := httptest.NewServer(service.Router)
	defer server.Close()
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	project := spaceProject(t, ana, space)
	created := createArtifact(t, ana, space, "notes.md", []byte("first words"))
	key := "file:" + created.ID

	member := dialRoom(t, server, accessToken(t, ben))
	opened := openRoom(t, member, map[string]any{"space": space, "key": key, "options": map[string]any{"file": created.ID}})
	if roomOptions, _ := opened["options"].(map[string]any); opened["role"] != "edit" || roomOptions["file"] != created.ID ||
		roomOptions["sealed"] != nil || roomOptions["project"] != nil {
		t.Fatalf("a Space member opened %v", opened)
	}
	closeRoom(member)

	refusedFileRoom(t, server, eve, space, key, map[string]any{"file": created.ID}, wire.CloseForbidden)
	refusedFileRoom(t, server, ana, space, "sealed:"+created.ID,
		map[string]any{"file": created.ID, "project": project, "sealed": true}, wire.CloseBadOpen)
	if got := readArtifact(ana, space, created.ID); got.VersionCount != 1 {
		t.Fatalf("the room saved a version itself: %+v", got)
	}
}
