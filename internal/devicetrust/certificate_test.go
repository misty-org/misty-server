package devicetrust

import (
	"bytes"
	"crypto/ed25519"
	"testing"
)

func TestCertificatesRoundTripAndRefuseTampering(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{4}, ed25519.SeedSize))
	cert := Certificate{UserID: "usr_a", DeviceID: "dev_new", PublicKey: bytes.Repeat([]byte{1}, 32), SignerKind: SignerDevice, SignerID: "dev_old", CreatedMS: 9}
	raw := cert.Bytes()
	signature := ed25519.Sign(key, raw)
	decoded, err := Decode(raw)
	if err != nil || decoded.SignerID != "dev_old" || !bytes.Equal(decoded.PublicKey, cert.PublicKey) {
		t.Fatalf("Decode() = %#v, %v", decoded, err)
	}
	if !Verify(key.Public().(ed25519.PublicKey), raw, signature) {
		t.Fatal("a good signature was refused")
	}
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-1] ^= 1
	if Verify(key.Public().(ed25519.PublicKey), tampered, signature) {
		t.Fatal("a tampered certificate verified")
	}
	for _, bad := range []Certificate{
		{UserID: "usr_a", DeviceID: "dev_new", PublicKey: []byte{1}, SignerKind: SignerSelf},
		{UserID: "usr_a", DeviceID: "dev_new", PublicKey: cert.PublicKey, SignerKind: SignerDevice},
		{UserID: "usr_a", DeviceID: "dev_new", PublicKey: cert.PublicKey, SignerKind: SignerDevice, SignerID: "dev_new"},
		{UserID: "usr_a", DeviceID: "dev_new", PublicKey: cert.PublicKey, SignerKind: SignerSelf, SignerID: "dev_old"},
		{UserID: "usr_a", DeviceID: "dev_new", PublicKey: cert.PublicKey, SignerKind: "server"},
	} {
		if _, err := Decode(bad.Bytes()); err == nil {
			t.Fatalf("a malformed certificate decoded: %#v", bad)
		}
	}
	if _, err := Decode(append(raw, 0)); err == nil {
		t.Fatal("trailing bytes were accepted")
	}
}
