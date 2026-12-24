package api

import "testing"

func TestParseInternalURL(t *testing.T) {
	allowed := map[string]string{
		"":                        "",
		"   ":                     "",
		"http://10.42.0.15:8080":  "http://10.42.0.15:8080",
		"http://10.42.0.15:8080/": "http://10.42.0.15:8080",
		"http://172.16.0.5:8080":  "http://172.16.0.5:8080",
		"http://192.168.1.9:8080": "http://192.168.1.9:8080",
		"http://127.0.0.1:8080":   "http://127.0.0.1:8080",
		"http://[::1]:8080":       "http://[::1]:8080",
		"http://[fd00::1]:8080":   "http://[fd00::1]:8080",
		"https://10.0.0.1:8443":   "https://10.0.0.1:8443",
		"http://localhost:8080":   "http://localhost:8080",
	}
	for input, want := range allowed {
		parsed, err := ParseInternalURL(input)
		if err != nil {
			t.Fatalf("ParseInternalURL(%q) error = %v", input, err)
		}
		got := ""
		if parsed != nil {
			got = parsed.String()
		}
		if got != want {
			t.Fatalf("ParseInternalURL(%q) = %q, want %q", input, got, want)
		}
	}

	rejected := []string{
		"http://8.8.8.8:8080",
		"https://1.1.1.1:443",
		"http://169.254.169.254",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]:80",
		"http://[fe80::1]:8080",
		"http://0.0.0.0:8080",
		"http://evil.example.com:8080",
		"ws://127.0.0.1:8080",
		"wss://10.0.0.1:8080",
		"file:///etc/passwd",
		"http://10.42.0.15:8080/v1",
		"http://10.42.0.15:8080?x=1",
		"http://user:pass@10.42.0.15:8080",
	}
	for _, input := range rejected {
		if parsed, err := ParseInternalURL(input); err == nil {
			t.Fatalf("ParseInternalURL(%q) unexpectedly accepted %q", input, parsed)
		}
	}
}
