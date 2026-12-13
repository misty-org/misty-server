package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strings"

	"golang.org/x/crypto/hkdf"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const (
	atRestFormat    byte = 1
	atRestKeyID     byte = 1
	atRestPurpose        = "misty data at rest v1"
	atRestNonce          = 12
	AtRestOverhead       = 2 + atRestNonce + 16
	DataKeyVariable      = "SPACE_LINK_ENCRYPTION_KEY"
)

type AtRest struct {
	keys    map[byte]cipher.AEAD
	current byte
}

func ParseEncryptionKey(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("space link encryption key is required")
	}
	if decoded, err := base64.StdEncoding.DecodeString(value); err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	if decoded, err := hex.DecodeString(value); err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	if len(value) == 32 {
		return []byte(value), nil
	}
	return nil, errors.New("space link encryption key must be 32 bytes, base64, or hexadecimal")
}

func AtRestFromEnv() (*AtRest, error) {
	raw, err := ParseEncryptionKey(config.Getenv(DataKeyVariable))
	if err != nil {
		return nil, err
	}
	return NewAtRest(raw)
}

func NewAtRest(raw []byte) (*AtRest, error) {
	if len(raw) < 32 {
		return nil, errors.New("the data key must be at least 32 bytes")
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, raw, nil, []byte(atRestPurpose)), key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &AtRest{keys: map[byte]cipher.AEAD{atRestKeyID: aead}, current: atRestKeyID}, nil
}

func atRestBinding(table, column, rowID string) []byte {
	return []byte("misty/" + table + "/" + column + "/" + rowID)
}

func (a *AtRest) Seal(table, column, rowID string, plain []byte) ([]byte, error) {
	aead := a.keys[a.current]
	out := make([]byte, 2+atRestNonce, AtRestOverhead+len(plain))
	out[0], out[1] = atRestFormat, a.current
	if _, err := rand.Read(out[2:]); err != nil {
		return nil, err
	}
	return aead.Seal(out, out[2:], plain, atRestBinding(table, column, rowID)), nil
}

func (a *AtRest) Open(table, column, rowID string, sealed []byte) ([]byte, error) {
	if len(sealed) < AtRestOverhead || sealed[0] != atRestFormat {
		return nil, ErrSealed
	}
	aead, ok := a.keys[sealed[1]]
	if !ok {
		return nil, ErrSealed
	}
	plain, err := aead.Open(nil, sealed[2:2+atRestNonce], sealed[2+atRestNonce:], atRestBinding(table, column, rowID))
	if err != nil {
		return nil, ErrSealed
	}
	return plain, nil
}
