package main

import (
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const (
	mistyHome    = "/etc/misty"
	settingsRoot = "/run/misty/settings"
	settingsFile = settingsRoot + "/env"
	apiPort      = "8080"
)

type setting struct{ Name, Where string }

var (
	confSettings = []setting{
		{"MISTY_URL", "misty.conf [server]"},
		{"MISTY_EMAIL", "misty.conf [server]"},
		{"MISTY_MIN_APP_VERSION", "misty.conf [server]"},
	}
	fileSettings = []setting{
		{"DB_NAME", "database.env"},
		{"DB_USER", "database.env"},
		{"DB_MIGRATION_USER", "database.env"},
		{"CLOUDFLARE_API_TOKEN", "cloudflare.env"},
	}
	googleSettings = []setting{
		{"GOOGLE_CLIENT_ID", "oauth.env"},
		{"GOOGLE_CLIENT_SECRET", "oauth.env"},
	}
	mailSettings  = []string{"MAILJET_API_KEY", "MAILJET_SECRET_KEY", "MISTY_EMAIL_FROM"}
	appleSettings = []setting{
		{"APNS_TEAM_ID", "apns.env"},
		{"APNS_KEY_ID", "apns.env"},
		{"APNS_BUNDLE_ID", "apns.env"},
		{"APNS_PRIVATE_KEY", "apns.env"},
	}
	pushSettings = []string{"APNS_TEAM_ID", "APNS_KEY_ID", "APNS_BUNDLE_ID", "APNS_PRIVATE_KEY"}
)

func parseSections(text string) map[string]map[string]string {
	sections := map[string]map[string]string{}
	current := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = strings.TrimSpace(line[1 : len(line)-1])
			if sections[current] == nil {
				sections[current] = map[string]string{}
			}
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found || current == "" {
			continue
		}
		sections[current][strings.TrimSpace(name)] = unquote(strings.TrimSpace(value))
	}
	return sections
}

func parseEnv(text string) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		values[strings.TrimSpace(name)] = unquote(strings.TrimSpace(value))
	}
	return values
}

func unquote(value string) string {
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], `'\''`, "'")
	}
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		return value[1 : len(value)-1]
	}
	return value
}

func quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func render(values map[string]string) string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	var out strings.Builder
	for _, name := range names {
		out.WriteString(name + "=" + quote(values[name]) + "\n")
	}
	return out.String()
}

func hostRoot(root string) (string, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(root), "~/.misty")
	if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
		return "", fmt.Errorf("MISTY_ROOT in misty.conf must be a folder under ~/.misty, not %q", root)
	}
	return filepath.Join(mistyHome, rest), nil
}

func readOptional(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return map[string]string{}
	}
	return parseEnv(string(data))
}

func gather(home string) (map[string]string, error) {
	confData, err := os.ReadFile(filepath.Join(home, "misty.conf"))
	if err != nil {
		return nil, fmt.Errorf("misty.conf is not in %s: the settings service mounts ~/.misty there", home)
	}
	sections := parseSections(string(confData))
	root, err := hostRoot(sections["metadata"]["MISTY_ROOT"])
	if err != nil {
		return nil, err
	}
	if home != mistyHome {
		root = filepath.Join(home, strings.TrimPrefix(root, mistyHome))
	}
	all := map[string]string{}
	for name, value := range sections["server"] {
		all[name] = value
	}
	for _, file := range []string{"cloudflare.env", "oauth.env", "database.env", "mailjet.env", "apns.env"} {
		for name, value := range readOptional(filepath.Join(root, ".env", "server", file)) {
			all[name] = value
		}
	}
	for name, value := range readOptional(filepath.Join(root, ".env", "cloud", "compose.env")) {
		if name == "BILLING_URL" {
			all[name] = value
		}
	}
	var missing []string
	for _, list := range [][]setting{confSettings, fileSettings} {
		for _, s := range list {
			if strings.TrimSpace(all[s.Name]) == "" {
				missing = append(missing, fmt.Sprintf("%s in %s", s.Name, s.Where))
			}
		}
	}
	if owner := strings.TrimSpace(all["MISTY_OWNER_EMAIL"]); owner != "" {
		if address, err := mail.ParseAddress(owner); err != nil || address.Address != owner {
			return nil, fmt.Errorf("MISTY_OWNER_EMAIL must be a plain email address, not %q, in misty.conf [server]", owner)
		}
	}
	missing = append(missing, checkGoogleSettings(all)...)
	switch all["MISTY_EMAIL"] {
	case "on":
		for _, name := range mailSettings {
			if strings.TrimSpace(all[name]) == "" {
				missing = append(missing, name+" in mailjet.env")
			}
		}
	case "off", "":
	default:
		return nil, fmt.Errorf("MISTY_EMAIL must be on or off, not %q, in misty.conf [server]", all["MISTY_EMAIL"])
	}
	pushMissing, err := checkPushSettings(all)
	if err != nil {
		return nil, err
	}
	missing = append(missing, pushMissing...)
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	return all, nil
}

func checkGoogleSettings(all map[string]string) []string {
	var anySet bool
	for _, s := range googleSettings {
		if strings.TrimSpace(all[s.Name]) != "" {
			anySet = true
			break
		}
	}
	if !anySet {
		return nil
	}
	var missing []string
	for _, s := range googleSettings {
		if strings.TrimSpace(all[s.Name]) == "" {
			missing = append(missing, fmt.Sprintf("%s in %s", s.Name, s.Where))
		}
	}
	return missing
}

func checkPushSettings(all map[string]string) ([]string, error) {
	var anySet bool
	for _, s := range appleSettings {
		if strings.TrimSpace(all[s.Name]) != "" {
			anySet = true
			break
		}
	}
	if !anySet {
		return nil, nil
	}
	var missing []string
	for _, s := range appleSettings {
		if strings.TrimSpace(all[s.Name]) == "" {
			missing = append(missing, fmt.Sprintf("%s in %s", s.Name, s.Where))
		}
	}
	return missing, nil
}

func pick(all map[string]string, names ...string) map[string]string {
	out := map[string]string{}
	for _, name := range names {
		if value := strings.TrimSpace(all[name]); value != "" {
			out[name] = value
		}
	}
	return out
}

func serviceSettings(all map[string]string) map[string]map[string]string {
	database := []string{"DB_NAME", "DB_USER", "DB_MIGRATION_USER"}
	setup := pick(all, "MISTY_URL", "BILLING_URL", "CLOUDFLARE_API_TOKEN")
	setup["MISTY_PORT"] = apiPort
	api := pick(all, append([]string{"MISTY_URL", "MISTY_OWNER_EMAIL", "MISTY_EMAIL", "MISTY_MIN_APP_VERSION",
		"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "DB_NAME", "DB_USER",
		"MAILJET_API_KEY", "MAILJET_SECRET_KEY", "MISTY_EMAIL_FROM"}, pushSettings...)...)
	api["MISTY_PORT"] = apiPort
	alerts := pick(all, append([]string{"MISTY_URL"}, database...)...)
	alerts["MISTY_PORT"] = apiPort
	return map[string]map[string]string{
		"setup":    setup,
		"api":      api,
		"migrate":  pick(all, database...),
		"backups":  pick(all, append([]string{"MISTY_URL"}, database...)...),
		"alerts":   alerts,
		"postgres": {"POSTGRES_USER": all["DB_MIGRATION_USER"], "POSTGRES_DB": all["DB_NAME"]},
	}
}

func runSettings() error {
	all, err := gather(mistyHome)
	if err != nil {
		return err
	}
	services := serviceSettings(all)
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		dir := filepath.Join(settingsRoot, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "env"), []byte(render(services[name])), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("settings: wrote the settings of %s\n", strings.Join(names, ", "))
	return nil
}

func loadSettings() error {
	data, err := os.ReadFile(settingsFile)
	if err != nil {
		return nil
	}
	for name, value := range parseEnv(string(data)) {
		if _, set := config.LookupEnv(name); !set {
			if err := os.Setenv(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}
