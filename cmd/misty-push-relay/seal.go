package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	sealKeyFile   = "seal.key"
	targetVersion = "1."
	maxTargetID   = 1024
)

var errUnknownTarget = errors.New("unknown target")

type target struct {
	Kind        string
	Environment string
	Token       string
}

type sealer struct{ aead cipher.AEAD }

func openSealer(dir string) (*sealer, error) {
	path := filepath.Join(dir, sealKeyFile)
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		if _, err := file.Write(key); err != nil {
			file.Close()
			return nil, err
		}
		if err := file.Sync(); err != nil {
			file.Close()
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("%s must hold 32 bytes", path)
	}
	return newSealer(key)
}

func newSealer(key []byte) (*sealer, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &sealer{aead: aead}, nil
}

func targetBinding(origin string, pinned ed25519.PublicKey) []byte {
	return []byte("misty-push-relay target\n" + origin + "\n" + base64.RawURLEncoding.EncodeToString(pinned))
}

func (s *sealer) seal(origin string, pinned ed25519.PublicKey, t target) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	plain := []byte(t.Kind + "\n" + t.Environment + "\n" + t.Token)
	sealed := s.aead.Seal(nonce, nonce, plain, targetBinding(origin, pinned))
	return targetVersion + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *sealer) open(origin string, pinned ed25519.PublicKey, id string) (target, error) {
	if len(id) > maxTargetID || !strings.HasPrefix(id, targetVersion) {
		return target{}, errUnknownTarget
	}
	sealed, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(id, targetVersion))
	if err != nil || len(sealed) < s.aead.NonceSize()+s.aead.Overhead() {
		return target{}, errUnknownTarget
	}
	nonce, body := sealed[:s.aead.NonceSize()], sealed[s.aead.NonceSize():]
	plain, err := s.aead.Open(nil, nonce, body, targetBinding(origin, pinned))
	if err != nil {
		return target{}, errUnknownTarget
	}
	parts := strings.Split(string(plain), "\n")
	if len(parts) != 3 {
		return target{}, errUnknownTarget
	}
	return target{Kind: parts[0], Environment: parts[1], Token: parts[2]}, nil
}
