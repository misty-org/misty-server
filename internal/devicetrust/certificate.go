package devicetrust

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
)

const (
	CertificateDomain = "misty.device.certificate.v1"
	SignerSelf        = "self"
	SignerDevice      = "device"
	SignerRecovery    = "recovery"
	maxField          = 128
	maxCertificate    = 4096
)

var ErrMalformed = errors.New("malformed device certificate")

type Certificate struct {
	UserID     string
	DeviceID   string
	PublicKey  []byte
	SignerKind string
	SignerID   string
	CreatedMS  uint64
}

func appendBytes(buf, value []byte) []byte {
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(value)))
	return append(buf, value...)
}

func (c Certificate) Bytes() []byte {
	buf := appendBytes(nil, []byte(CertificateDomain))
	buf = appendBytes(buf, []byte(c.UserID))
	buf = appendBytes(buf, []byte(c.DeviceID))
	buf = appendBytes(buf, c.PublicKey)
	buf = appendBytes(buf, []byte(c.SignerKind))
	buf = appendBytes(buf, []byte(c.SignerID))
	return binary.BigEndian.AppendUint64(buf, c.CreatedMS)
}

func Decode(raw []byte) (Certificate, error) {
	if len(raw) > maxCertificate {
		return Certificate{}, ErrMalformed
	}
	rest := raw
	field := func() ([]byte, bool) {
		if len(rest) < 4 {
			return nil, false
		}
		n := int(binary.BigEndian.Uint32(rest))
		rest = rest[4:]
		if n > maxField || len(rest) < n {
			return nil, false
		}
		out := append([]byte(nil), rest[:n]...)
		rest = rest[n:]
		return out, true
	}
	parts := make([][]byte, 6)
	for i := range parts {
		value, ok := field()
		if !ok {
			return Certificate{}, ErrMalformed
		}
		parts[i] = value
	}
	if len(rest) != 8 || string(parts[0]) != CertificateDomain {
		return Certificate{}, ErrMalformed
	}
	c := Certificate{UserID: string(parts[1]), DeviceID: string(parts[2]), PublicKey: parts[3],
		SignerKind: string(parts[4]), SignerID: string(parts[5]), CreatedMS: binary.BigEndian.Uint64(rest)}
	if len(c.PublicKey) != ed25519.PublicKeySize || c.UserID == "" || c.DeviceID == "" {
		return Certificate{}, ErrMalformed
	}
	switch c.SignerKind {
	case SignerSelf, SignerRecovery:
		if c.SignerID != "" {
			return Certificate{}, ErrMalformed
		}
	case SignerDevice:
		if c.SignerID == "" || c.SignerID == c.DeviceID {
			return Certificate{}, ErrMalformed
		}
	default:
		return Certificate{}, ErrMalformed
	}
	if string(c.Bytes()) != string(raw) {
		return Certificate{}, ErrMalformed
	}
	return c, nil
}

func Verify(signerKey, certificate, signature []byte) bool {
	return len(signerKey) == ed25519.PublicKeySize && len(signature) == ed25519.SignatureSize &&
		ed25519.Verify(ed25519.PublicKey(signerKey), certificate, signature)
}
