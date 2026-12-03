package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

var requiredInputs = []struct{ Name, Where string }{
	{"MISTY_HOSTNAME", "misty.conf [server]"},
	{"CLOUDFLARE_API_TOKEN", "<MISTY_ROOT>/.env/server/cloudflare.env"},
}

type Inputs struct {
	Hostname  string
	Token     string
	AccountID string
	ZoneID    string
	APIURL    string
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func readInputs(getenv func(string) string) (Inputs, error) {
	var missing []string
	for _, input := range requiredInputs {
		if strings.TrimSpace(getenv(input.Name)) == "" {
			missing = append(missing, fmt.Sprintf("%s in %s", input.Name, input.Where))
		}
	}
	if len(missing) > 0 {
		return Inputs{}, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	inputs := Inputs{
		Hostname: strings.ToLower(strings.TrimSpace(getenv("MISTY_HOSTNAME"))),
		Token:    strings.TrimSpace(getenv("CLOUDFLARE_API_TOKEN")),
		APIURL:   strings.TrimRight(strings.TrimSpace(getenv("MISTY_CLOUDFLARE_API_URL")), "/"),
	}
	if inputs.APIURL == "" {
		inputs.APIURL = "https://api.cloudflare.com/client/v4"
	}
	if err := validHostname("MISTY_HOSTNAME", inputs.Hostname); err != nil {
		return Inputs{}, err
	}
	if strings.ContainsAny(inputs.Token, " \t\r\n\"\\") {
		return Inputs{}, fmt.Errorf("CLOUDFLARE_API_TOKEN has an invalid format")
	}
	return inputs, nil
}

func validHostname(name, host string) error {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return fmt.Errorf("%s must be a DNS name such as cloud.misty.example, without scheme or path", name)
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return fmt.Errorf("%s must be a DNS name such as cloud.misty.example, without scheme or path", name)
		}
	}
	return nil
}

type Names = serverenv.Names

func resourceNames(hostname string) Names { return serverenv.ResourceNames(hostname) }
