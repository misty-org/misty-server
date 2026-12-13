package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func settingsHome(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	write := func(path, text string) {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("misty.conf", "[metadata]\nMISTY_ROOT = ~/.misty/rel/1.0.0\n\n[server]\nMISTY_URL=api.example.com\nMISTY_OWNER_EMAIL=owner@example.com\nMISTY_EMAIL=off\nMISTY_MIN_APP_VERSION=0.0.0\nMISTY_PUSH_APPLE=relay\nMISTY_PUSH_RELAY_URL=https://push.mistysys.com\n")
	for name, text := range files {
		write("rel/1.0.0/.env/server/"+name, text)
	}
	return home
}

var serverFiles = map[string]string{
	"cloudflare.env": "CLOUDFLARE_API_TOKEN=cf-token\n",
	"oauth.env":      "GOOGLE_CLIENT_ID=id\nGOOGLE_CLIENT_SECRET=it's secret\n",
	"database.env":   "DB_NAME=misty\nDB_USER=misty_app\nDB_MIGRATION_USER=misty\n",
}

func TestSettingsReadsMistyConfAndTheEnvFolder(t *testing.T) {
	all, err := gather(settingsHome(t, serverFiles))
	if err != nil {
		t.Fatal(err)
	}
	if all["MISTY_URL"] != "api.example.com" || all["DB_NAME"] != "misty" || all["CLOUDFLARE_API_TOKEN"] != "cf-token" {
		t.Fatalf("settings = %v", all)
	}
}

func TestSettingsNamesWhatIsMissingAndWhereItGoes(t *testing.T) {
	_, err := gather(settingsHome(t, map[string]string{"cloudflare.env": "CLOUDFLARE_API_TOKEN=x\n"}))
	if err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID in oauth.env") || !strings.Contains(err.Error(), "DB_NAME in database.env") {
		t.Fatalf("err = %v", err)
	}
	if _, err := gather(t.TempDir()); err == nil || !strings.Contains(err.Error(), "misty.conf is not in") {
		t.Fatalf("err = %v", err)
	}
}

func TestEachServiceGetsOnlyItsOwnSettings(t *testing.T) {
	all, err := gather(settingsHome(t, serverFiles))
	if err != nil {
		t.Fatal(err)
	}
	services := serviceSettings(all)
	if services["setup"]["CLOUDFLARE_API_TOKEN"] != "cf-token" || services["setup"]["MISTY_PORT"] != apiPort {
		t.Fatalf("setup = %v", services["setup"])
	}
	for _, name := range []string{"api", "migrate", "backups", "alerts", "postgres"} {
		if _, has := services[name]["CLOUDFLARE_API_TOKEN"]; has {
			t.Fatalf("%s holds the Cloudflare token", name)
		}
	}
	if services["api"]["GOOGLE_CLIENT_SECRET"] != "it's secret" {
		t.Fatalf("api = %v", services["api"])
	}
	if _, has := services["migrate"]["GOOGLE_CLIENT_SECRET"]; has {
		t.Fatal("migrate holds the Google secret")
	}
	if services["postgres"]["POSTGRES_USER"] != "misty" || services["postgres"]["POSTGRES_DB"] != "misty" {
		t.Fatalf("postgres = %v", services["postgres"])
	}
}

func TestRenderedSettingsReadBackAndSurviveAShell(t *testing.T) {
	values := map[string]string{"A": "plain", "B": "it's got 'quotes' and $dollars and spaces"}
	back := parseEnv(render(values))
	if back["A"] != "plain" || back["B"] != values["B"] {
		t.Fatalf("round trip = %v", back)
	}
	if !strings.Contains(render(values), `B='it'\''s got`) {
		t.Fatalf("not shell quoted: %s", render(values))
	}
}

func TestMailSettingsAreRequiredOnlyWhileEmailIsOn(t *testing.T) {
	home := settingsHome(t, serverFiles)
	conf := filepath.Join(home, "misty.conf")
	data, _ := os.ReadFile(conf)
	if err := os.WriteFile(conf, []byte(strings.Replace(string(data), "MISTY_EMAIL=off", "MISTY_EMAIL=on", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := gather(home); err == nil || !strings.Contains(err.Error(), "MAILJET_API_KEY in mailjet.env") {
		t.Fatalf("err = %v", err)
	}
}

func TestHostRootMustBeUnderTheMistyFolder(t *testing.T) {
	if _, err := hostRoot("/etc/elsewhere"); err == nil {
		t.Fatal("a root outside ~/.misty was accepted")
	}
	if root, err := hostRoot("~/.misty/rel/1.0.0"); err != nil || root != mistyHome+"/rel/1.0.0" {
		t.Fatalf("root = %q, %v", root, err)
	}
}

func TestCoreKeysAreOptionalAndReachOnlyTheAPI(t *testing.T) {
	all, err := gather(settingsHome(t, serverFiles))
	if err != nil {
		t.Fatal(err)
	}
	if _, has := serviceSettings(all)["api"]["OPENROUTER_API_KEY"]; has {
		t.Fatal("the API got an OpenRouter key no file set")
	}
	files := map[string]string{"core.env": "OPENROUTER_API_KEY=or-key\nELEVENLABS_API_KEY=el-key\n"}
	for name, text := range serverFiles {
		files[name] = text
	}
	if all, err = gather(settingsHome(t, files)); err != nil {
		t.Fatal(err)
	}
	services := serviceSettings(all)
	if services["api"]["OPENROUTER_API_KEY"] != "or-key" || services["api"]["ELEVENLABS_API_KEY"] != "el-key" {
		t.Fatalf("api = %v", services["api"])
	}
	for _, name := range []string{"setup", "migrate", "backups", "alerts", "postgres"} {
		for _, key := range coreSettings {
			if _, has := services[name][key]; has {
				t.Fatalf("%s holds %s", name, key)
			}
		}
	}
}
