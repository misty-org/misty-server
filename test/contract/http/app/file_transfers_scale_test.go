package app

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/app"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func startReplicaFiles(t *testing.T, existing *apitest.Server) *filesServer {
	t.Helper()
	var s *apitest.Server
	if existing == nil {
		s = apitest.Start(t)
	} else {
		server, err := CreateServerWithStore(existing.Blobs)
		if err != nil {
			t.Fatal(err)
		}
		if err := server.MountHandlers(); err != nil {
			t.Fatal(err)
		}
		if err := server.Database.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Database.Conn.Close() })
		s = &apitest.Server{Server: server, Blobs: existing.Blobs, T: t}
	}
	if err := s.StartRealtime(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Realtime.Close() })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	internalURL := "http://" + listener.Addr().String()
	if err := s.Realtime.SetInternalURL(internalURL); err != nil {
		t.Fatal(err)
	}
	server := NewHTTPServer(listener.Addr().String(), s.Router)
	server.ReadTimeout = 400 * time.Millisecond
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return &filesServer{Server: s, http: server, url: internalURL}
}

func (s *filesServer) rawRequest(p *apitest.Person, method, path string, data []byte, extra http.Header) partResult {
	request, err := http.NewRequest(method, s.url+path, bytes.NewReader(data))
	if err != nil {
		return partResult{err: err}
	}
	request.Header.Set("Origin", "tauri://localhost")
	request.Header.Set("X-Misty-CSRF", "1")
	request.Header.Set("DPoP", p.Key.Proof(method, path, ""))
	for _, cookie := range p.Cookies {
		request.AddCookie(cookie)
	}
	for k, vals := range extra {
		for _, v := range vals {
			request.Header.Add(k, v)
		}
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return partResult{err: err}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return partResult{status: response.StatusCode, header: response.Header, body: body, err: err}
}

func TestCrossReplicaFileTransferProxiesPartsAndGuardsLoopsAndSSRF(t *testing.T) {
	replicaA := startReplicaFiles(t, nil)
	replicaB := startReplicaFiles(t, replicaA.Server)

	laptop, phone, desk := replicaA.devices(t, "multi")
	id := replicaA.transfer(t, desk, laptop, phone)

	// Route row should point to replicaA.
	owner, found, err := replicaA.Database.FileTransferRouteOwner(t.Context(), id)
	if err != nil || !found || owner != replicaA.url {
		t.Fatalf("route = (%q, %v, %v), want (%q, true, nil)", owner, found, err, replicaA.url)
	}

	// Stream part 0 through replicaB (non-owner) on BOTH PUT and GET.
	part0 := make([]byte, 1<<20)
	_, _ = rand.Read(part0)
	sent0 := replicaB.part(laptop, http.MethodPut, id, 0, part0, false)
	time.Sleep(150 * time.Millisecond)
	got0 := replicaB.part(phone, http.MethodGet, id, 0, nil, false)().want(t, http.StatusOK, "")
	if !bytes.Equal(got0.body, part0) {
		t.Fatalf("part 0 arrived with %d bytes, want %d", len(got0.body), len(part0))
	}
	if origins := got0.header.Values("Access-Control-Allow-Origin"); len(origins) > 1 {
		t.Fatalf("duplicate CORS headers on proxied transfer: %v", origins)
	}

	// Read part 1 from replicaB while sending part 1 directly to replicaA (mixed replicas).
	part1 := []byte("final proxied chunk")
	reading1 := replicaB.part(phone, http.MethodGet, id, 1, nil, false)
	sent0().want(t, http.StatusNoContent, "")
	time.Sleep(150 * time.Millisecond)
	sent1 := replicaA.part(laptop, http.MethodPut, id, 1, part1, true)
	got1 := reading1().want(t, http.StatusOK, "")
	if !bytes.Equal(got1.body, part1) || got1.header.Get("X-Misty-Last") != "1" || got1.header.Get("X-Misty-Hash") != partHash {
		t.Fatalf("part 1 = %q headers=%v", got1.body, got1.header)
	}

	// DELETE hitting replicaB proxies to replicaA, finishes transfer, and deletes the route row.
	replicaB.rawRequest(phone, http.MethodDelete, "/v1/me/files/transfers/"+id, nil, nil).want(t, http.StatusNoContent, "")
	sent1().want(t, http.StatusNoContent, "")
	if owner, found, err := replicaA.Database.FileTransferRouteOwner(t.Context(), id); err != nil || found {
		t.Fatalf("route survived DELETE: (%q, %v, %v)", owner, found, err)
	}

	// Hop guard: a request arriving at replicaB with X-Misty-Internal-Hop already set must not proxy again.
	id2 := replicaA.transfer(t, desk, laptop, phone)
	hopHeader := http.Header{api.InternalHopHeader: []string{"1"}}
	replicaB.rawRequest(phone, http.MethodGet, fmt.Sprintf("/v1/me/files/transfers/%s/parts/0", id2), nil, hopHeader).
		want(t, http.StatusBadGateway, "internal_proxy_loop")

	// SSRF guard: a tampered route pointing to link-local metadata IP must be refused without dialing.
	const ssrfID = "ssrf-guard-transfer-id-0001"
	if err := replicaA.Database.PutFileTransferRoute(t.Context(), ssrfID, "http://169.254.169.254", time.Now().UTC().Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	replicaB.rawRequest(phone, http.MethodGet, fmt.Sprintf("/v1/me/files/transfers/%s/parts/0", ssrfID), nil, nil).
		want(t, http.StatusBadGateway, "invalid_internal_route")

	// Expired route is ignored by lookups and cleaned up by PurgeExpiredFileTransferRoutes.
	const expiredID = "expired-route-id-0001"
	if err := replicaA.Database.PutFileTransferRoute(t.Context(), expiredID, replicaA.url, time.Now().UTC().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := replicaA.Database.FileTransferRouteOwner(t.Context(), expiredID); err != nil || found {
		t.Fatalf("expired route lookup = (%v, %v), want (false, nil)", found, err)
	}
	purged, err := replicaA.Database.PurgeExpiredFileTransferRoutes(t.Context(), 100)
	if err != nil || purged < 1 {
		t.Fatalf("PurgeExpiredFileTransferRoutes = (%d, %v), want >=1", purged, err)
	}
}
