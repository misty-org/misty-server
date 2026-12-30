package db

import (
	"crypto/rand"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func ValidDevicePairingOfferID(id string) bool {
	return devicePairingOfferIDPattern.MatchString(id)
}

func NormalizePairingCode(input string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(input)) {
		switch {
		case r == '-' || r == ' ':
			continue
		case strings.ContainsRune(deviceConfirmAlphabet, r):
			b.WriteRune(r)
		default:
			return "", false
		}
		if b.Len() > DevicePairingCodeLength {
			return "", false
		}
	}
	code := b.String()
	return code, len(code) == DevicePairingCodeLength
}

func FormatPairingCode(code string) string {
	if len(code) != DevicePairingCodeLength {
		return code
	}
	return code[:DevicePairingPrefixLength] + "-" + code[DevicePairingPrefixLength:]
}

func HashPairingCode(code string) string {
	return security.HashToken("misty-device-pair:" + code)
}

func newPairingCode() (string, error) {
	raw := make([]byte, DevicePairingCodeLength)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	chars := make([]byte, DevicePairingCodeLength)
	for i, b := range raw {
		chars[i] = deviceConfirmAlphabet[int(b)%len(deviceConfirmAlphabet)]
	}
	return string(chars), nil
}
