package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/deploy/setup/fakecloudflare"
)

const (
	testAccount = "0123456789abcdef0123456789abcdef"
	testZone    = "fedcba9876543210fedcba9876543210"
)

type harness struct {
	fake   *fakecloudflare.Fake
	inputs Inputs
	store  *Store
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWith(t, nil)
}

func newHarnessWith(t *testing.T, extra map[string]string) *harness {
	t.Helper()
	fake := fakecloudflare.New("cf-token", testAccount, testZone, "misty.example")
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	values := map[string]string{
		"MISTY_HOSTNAME": "cloud.misty.example", "MISTY_PORT": "8080", "CLOUDFLARE_API_TOKEN": "cf-token",
		"MISTY_CLOUDFLARE_API_URL": server.URL + "/client/v4",
	}
	for name, value := range extra {
		values[name] = value
	}
	inputs, err := readInputs(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	store, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ensureRoot(store); err != nil {
		t.Fatal(err)
	}
	return &harness{fake: fake, inputs: inputs, store: store}
}

func (h *harness) provision(t *testing.T) error {
	t.Helper()
	cf := newCloudflare(h.inputs)
	names := resourceNames(h.inputs.Hostname)
	ctx := context.Background()
	inputs := h.inputs
	if _, err := resolveZone(ctx, cf, &inputs); err != nil {
		return err
	}
	if err := provisionTunnel(ctx, cf, inputs, names, h.store); err != nil {
		return err
	}
	return provisionR2(ctx, cf, inputs, names, h.store)
}

func TestProvisionRoutesBillingThroughTheSameTunnel(t *testing.T) {
	h := newHarnessWith(t, map[string]string{"BILLING_HOSTNAME": "billing.misty.example"})
	if err := h.provision(t); err != nil {
		t.Fatal(err)
	}
	if len(h.fake.Tunnels) != 1 || len(h.fake.DNS) != 2 {
		t.Fatalf("resources: tunnels=%d dns=%d", len(h.fake.Tunnels), len(h.fake.DNS))
	}
	for _, host := range []string{"cloud.misty.example", "billing.misty.example"} {
		if record := h.fake.Record(host); record["type"] != "CNAME" || record["proxied"] != true {
			t.Fatalf("dns record for %s: %v", host, record)
		}
	}
	for _, config := range h.fake.Configs {
		ingress := config.(map[string]any)["ingress"].([]any)
		if len(ingress) != 3 {
			t.Fatalf("ingress %v", ingress)
		}
		routes := map[string]any{}
		for _, rule := range ingress[:2] {
			routes[rule.(map[string]any)["hostname"].(string)] = rule.(map[string]any)["service"]
		}
		if routes["cloud.misty.example"] != apiService("8080") || routes["billing.misty.example"] != billingService {
			t.Fatalf("ingress %v", ingress)
		}
	}
}

func TestProvisionCreatesEverythingOnce(t *testing.T) {
	h := newHarness(t)
	if err := h.provision(t); err != nil {
		t.Fatal(err)
	}
	fake := h.fake
	if len(fake.Tunnels) != 1 || len(fake.DNS) != 1 || len(fake.Tokens) != 2 || len(fake.Buckets) != 2 {
		t.Fatalf("resources: tunnels=%d dns=%d tokens=%d buckets=%d", len(fake.Tunnels), len(fake.DNS), len(fake.Tokens), len(fake.Buckets))
	}
	if record := fake.Record("cloud.misty.example"); record["type"] != "CNAME" || record["proxied"] != true || !strings.HasSuffix(record["content"].(string), ".cfargotunnel.com") {
		t.Fatalf("dns record %v", record)
	}
	for _, config := range fake.Configs {
		ingress := config.(map[string]any)["ingress"].([]any)
		if len(ingress) != 2 {
			t.Fatalf("ingress %v", ingress)
		}
		if first := ingress[0].(map[string]any); first["hostname"] != "cloud.misty.example" || first["path"] != nil || first["service"] != apiService("8080") {
			t.Fatalf("ingress %v", ingress)
		}
	}
	names := resourceNames("cloud.misty.example")
	if fake.Buckets[names.LibraryBucket].CORS == nil || fake.Buckets[names.BackupBucket].Lock == nil || fake.Buckets[names.BackupBucket].Lifecycle == nil {
		t.Fatal("bucket rules were not set")
	}
	for _, token := range fake.Tokens {
		if !strings.Contains(stringify(token.Policies), "_default_misty-") {
			t.Fatalf("token %s is not scoped to one bucket: %v", token.Name, token.Policies)
		}
	}
	library := fake.Tokens[h.store.Get("R2_ACCESS_KEY")]
	sum := sha256.Sum256([]byte(library.Value))
	if library.Name != names.LibraryToken || h.store.Get("R2_SECRET_KEY") != hex.EncodeToString(sum[:]) {
		t.Fatal("library credentials do not match the token")
	}
	for _, request := range fake.Requests {
		if strings.Contains(request, "/workers/") {
			t.Fatalf("setup still reaches Cloudflare Workers: %s", request)
		}
	}
	if h.store.Get("R2_ENDPOINT") != "https://"+testAccount+".r2.cloudflarestorage.com" {
		t.Fatalf("R2 endpoint %s: the account comes from the zone", h.store.Get("R2_ENDPOINT"))
	}
	if h.store.Has("PARTYKIT_HOST") {
		t.Fatal("setup still records a Worker host")
	}
	if !strings.HasPrefix(h.store.Get("CLOUDFLARE_TUNNEL_TOKEN"), "fake-tunnel-token-") {
		t.Fatal("tunnel token was not saved")
	}

	before := snapshot(h.store)
	requests := len(fake.Requests)
	if err := h.provision(t); err != nil {
		t.Fatal(err)
	}
	if len(fake.Tunnels) != 1 || len(fake.DNS) != 1 || len(fake.Tokens) != 2 {
		t.Fatal("a second run created again")
	}
	if fake.Count("POST /accounts/"+testAccount+"/tokens") != 2 || len(fake.Requests) == requests {
		t.Fatal("unexpected token requests")
	}
	if after := snapshot(h.store); after != before {
		t.Fatal("a second run changed stored values")
	}
}

func TestLostTokenSecretRollsTheSameToken(t *testing.T) {
	h := newHarness(t)
	if err := h.provision(t); err != nil {
		t.Fatal(err)
	}
	id, secret := h.store.Get("R2_ACCESS_KEY"), h.store.Get("R2_SECRET_KEY")
	h.store.Set("R2_SECRET_KEY", "")
	if err := h.provision(t); err != nil {
		t.Fatal(err)
	}
	if len(h.fake.Tokens) != 2 || h.store.Get("R2_ACCESS_KEY") != id || h.store.Get("R2_SECRET_KEY") == secret || !h.store.Has("R2_SECRET_KEY") {
		t.Fatal("expected the existing token's value to be rolled")
	}
}

func TestForeignDNSRecordStopsSetup(t *testing.T) {
	h := newHarness(t)
	h.fake.DNS["existing"] = map[string]any{"id": "existing", "type": "A", "name": "cloud.misty.example", "content": "203.0.113.1"}
	err := h.provision(t)
	if err == nil || !strings.Contains(err.Error(), "already has a A record") {
		t.Fatalf("expected a DNS conflict, got %v", err)
	}
	if h.fake.Count("POST /zones/") != 0 {
		t.Fatal("setup changed DNS despite the conflict")
	}
}

func TestWrongZoneStopsSetup(t *testing.T) {
	h := newHarness(t)
	h.fake.ZoneName = "other.example"
	if err := h.provision(t); err == nil || !strings.Contains(err.Error(), "no zone that holds") {
		t.Fatalf("expected a zone error, got %v", err)
	}
}

func TestOutageAfterASuccessfulRunKeepsTheStackStarting(t *testing.T) {
	h := newHarness(t)
	if err := provision(context.Background(), h.inputs, h.store); err != nil {
		t.Fatal(err)
	}
	h.fake.Fail = true
	if err := provision(context.Background(), h.inputs, h.store); err != nil {
		t.Fatalf("an outage after a successful run should not stop the stack: %v", err)
	}
	fresh := newHarness(t)
	fresh.fake.Fail = true
	if err := provision(context.Background(), fresh.inputs, fresh.store); err == nil {
		t.Fatal("a first run must fail while Cloudflare is down")
	}
}

func TestErrorsNeverCarryTheToken(t *testing.T) {
	h := newHarness(t)
	h.fake.APIToken = "another-token"
	err := h.provision(t)
	if err == nil || strings.Contains(err.Error(), "cf-token") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("unexpected error %v", err)
	}
}

func snapshot(store *Store) string {
	var b strings.Builder
	for _, name := range sortedKeys(store.Values) {
		b.WriteString(name + "=" + store.Values[name] + "\n")
	}
	return b.String()
}
