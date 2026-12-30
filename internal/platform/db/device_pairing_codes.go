package db

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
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

// PairingVerificationDigits deterministically derives a two-digit verification number
// (`00`–`99`) from the out-of-band pairing code and the phone's device identity and named keys.
// Both desktop and phone compute the exact same number locally to detect MITM or key substitution.
func PairingVerificationDigits(code, targetDeviceID, userPresentJKT, backgroundJKT string) string {
	normalized, ok := NormalizePairingCode(code)
	if !ok {
		normalized = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	}
	payload := "misty.pair.verify.v1\n" +
		normalized + "\n" +
		strings.ToLower(strings.TrimSpace(targetDeviceID)) + "\n" +
		strings.TrimSpace(userPresentJKT) + "\n" +
		strings.TrimSpace(backgroundJKT)
	sum := sha256.Sum256([]byte(payload))
	return fmt.Sprintf("%02d", binary.BigEndian.Uint32(sum[:4])%100)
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
