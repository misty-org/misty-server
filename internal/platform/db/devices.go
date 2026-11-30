package db

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var deviceIDPattern = regexp.MustCompile(`^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Device struct {
	ID, Name string
}

func ValidDeviceID(id string) bool { return deviceIDPattern.MatchString(id) }

func ValidDevice(device Device) bool {
	if !ValidDeviceID(device.ID) || !utf8.ValidString(device.Name) {
		return false
	}
	if count := utf8.RuneCountInString(device.Name); count < 1 || count > 64 || strings.TrimSpace(device.Name) == "" {
		return false
	}
	for _, r := range device.Name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
