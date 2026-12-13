package main

import (
	"strings"
	"testing"
)

func pushFiles(extra map[string]string) map[string]string {
	files := map[string]string{}
	for name, text := range serverFiles {
		files[name] = text
	}
	for name, text := range extra {
		files[name] = text
	}
	return files
}

func TestOnlyTheAPIReceivesAPNsSettings(t *testing.T) {
	home := settingsHome(t, pushFiles(map[string]string{
		"apns.env": "APNS_TEAM_ID=7D6BVN4W87\nAPNS_KEY_ID=ABCDE12345\nAPNS_BUNDLE_ID=com.mistysys.mobile\nAPNS_PRIVATE_KEY=MIGTAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBHkwdwIBAQQg\n", // gitleaks:allow
	}))
	all, err := gather(home)
	if err != nil {
		t.Fatal(err)
	}
	services := serviceSettings(all)
	api := services["api"]
	if api["APNS_PRIVATE_KEY"] == "" || api["APNS_TEAM_ID"] != "7D6BVN4W87" || api["APNS_KEY_ID"] != "ABCDE12345" || api["APNS_BUNDLE_ID"] != "com.mistysys.mobile" {
		t.Fatalf("api = %v", api)
	}
	for _, name := range []string{"setup", "migrate", "backups", "alerts", "postgres"} {
		for _, key := range pushSettings {
			if _, has := services[name][key]; has {
				t.Fatalf("%s holds %s", name, key)
			}
		}
	}
}

func TestPartialAPNsEnvRequiresAllFourValues(t *testing.T) {
	home := settingsHome(t, pushFiles(map[string]string{
		"apns.env": "APNS_PRIVATE_KEY=MIGTAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBHkwdwIBAQQg\n", // gitleaks:allow
	}))
	_, err := gather(home)
	for _, want := range []string{"APNS_TEAM_ID in apns.env", "APNS_KEY_ID in apns.env", "APNS_BUNDLE_ID in apns.env"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("partial apns.env = %v, want %s", err, want)
		}
	}
}

func TestMissingAPNsEnvIsAllowed(t *testing.T) {
	if _, err := gather(settingsHome(t, serverFiles)); err != nil {
		t.Fatalf("no apns.env = %v", err)
	}
}
