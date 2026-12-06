package security

import (
	"bytes"
	"testing"
)

func TestSealerBindsPurposeAndOwner(t *testing.T) {
	key := bytes.Repeat([]byte{3}, 32)
	totp, err := NewSealer(key, "misty totp v1")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewSealer(key, "misty other v1")
	sealed, err := totp.Seal([]byte("JBSWY3DPEHPK3PXP"), []byte("usr_a"))
	if err != nil || bytes.Contains(sealed, []byte("JBSWY3DPEHPK3PXP")) {
		t.Fatalf("Seal() = %x, %v", sealed, err)
	}
	if plain, err := totp.Open(sealed, []byte("usr_a")); err != nil || string(plain) != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("Open() = %q, %v", plain, err)
	}
	if _, err := totp.Open(sealed, []byte("usr_b")); err == nil {
		t.Fatal("a secret sealed for one account opened for another")
	}
	if _, err := other.Open(sealed, []byte("usr_a")); err == nil {
		t.Fatal("a secret sealed for one purpose opened for another")
	}
	if _, err := NewSealer([]byte("short"), "x"); err == nil {
		t.Fatal("a short key was accepted")
	}
}
