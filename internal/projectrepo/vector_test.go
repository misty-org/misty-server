package projectrepo

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
)

func vectorUpdate() Update {
	return Update{
		ProjectID: "prj_vector", Branch: "matt/login", Seq: 2, Prev: bytes.Repeat([]byte{1}, HashSize),
		Target: []byte("ciphertext"), Packs: [][]byte{bytes.Repeat([]byte{2}, HashSize)},
		UserID: "usr_matt", DeviceID: "dev_one", CreatedMS: 1765000000000,
	}
}

func TestUpdateEncodingVector(t *testing.T) {
	got := hex.EncodeToString(vectorUpdate().Hash())
	if got != vectorHash {
		t.Fatalf("update hash changed: %s", got)
	}
}

func TestUpdateSignatureVector(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	got := hex.EncodeToString(ed25519.Sign(key, vectorUpdate().SignedBytes()))
	if got != vectorSignature {
		t.Fatalf("update signature changed: %s", got)
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	u := vectorUpdate()
	u.Target = target()
	u.Signature = ed25519.Sign(key, u.SignedBytes())
	decoded, err := DecodeUpdate(u.SignedBytes(), u.Signature)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded.Hash(), u.Hash()) {
		t.Fatal("round trip changed the record")
	}
	for _, cut := range []int{1, 10, len(u.SignedBytes()) - 1} {
		if _, err := DecodeUpdate(u.SignedBytes()[:cut], u.Signature); err == nil {
			t.Fatalf("truncated record at %d accepted", cut)
		}
	}
	if _, err := DecodeUpdate(append(u.SignedBytes(), 0), u.Signature); err == nil {
		t.Fatal("trailing bytes accepted")
	}
}
