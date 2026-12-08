package api_test

import (
	"net"
	"testing"

	. "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func TestWorkflowHTTPRejectsPrivateAddresses(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "169.254.169.254", "::1", "fc00::1"} {
		if TestingIsPublicWorkflowIP(net.ParseIP(raw)) {
			t.Fatalf("private workflow address %s was accepted", raw)
		}
	}
	if !TestingIsPublicWorkflowIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public workflow address was rejected")
	}
}
