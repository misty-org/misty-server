package devicetrust

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
)

const (
	certificateVector          = "0000001b6d697374792e6465766963652e63657274696669636174652e7631000000087573725f6d617474000000076465765f6e657700000020010101010101010101010101010101010101010101010101010101010101010100000006646576696365000000076465765f6f6c640000019af232b200"
	certificateSignatureVector = "2c6266eb8251a1810769282cce4ecfd6a00b8addb926d9d1a3cab11fb8067a421f2ff9f74fbec569cd40449443e7a252db24222d457b2be7d57bc2d9fbd1f100"
)

func vectorCertificate() Certificate {
	return Certificate{UserID: "usr_matt", DeviceID: "dev_new", PublicKey: bytes.Repeat([]byte{1}, 32), SignerKind: SignerDevice, SignerID: "dev_old", CreatedMS: 1765000000000}
}

func TestCertificateVector(t *testing.T) {
	raw := vectorCertificate().Bytes()
	signature := ed25519.Sign(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)), raw)
	if hex.EncodeToString(raw) != certificateVector || hex.EncodeToString(signature) != certificateSignatureVector {
		t.Fatalf("certificate vector changed:\n%x\n%x", raw, signature)
	}
}
