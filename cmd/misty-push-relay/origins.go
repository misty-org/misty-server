package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/push"
)

const (
	originsFile    = "origins.json"
	maxKeyDocument = 4096
	lastSeenStep   = 24 * time.Hour
)

var errKeyChanged = errors.New("origin is pinned to another key")

type originRecord struct {
	Key        string    `json:"key"`
	LinkedAt   time.Time `json:"linked_at"`
	RelinkedAt time.Time `json:"relinked_at,omitzero"`
	LastSeen   time.Time `json:"last_seen"`
}

type originBook struct {
	mu      sync.RWMutex
	path    string
	records map[string]originRecord
	keys    map[string]ed25519.PublicKey
}

func openOriginBook(dir string) (*originBook, error) {
	book := &originBook{path: filepath.Join(dir, originsFile), records: map[string]originRecord{}, keys: map[string]ed25519.PublicKey{}}
	raw, err := os.ReadFile(book.path)
	if errors.Is(err, os.ErrNotExist) {
		return book, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &book.records); err != nil {
		return nil, fmt.Errorf("read %s: %w", book.path, err)
	}
	for origin, record := range book.records {
		key, err := base64.RawURLEncoding.DecodeString(record.Key)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("read %s: the key of %s is damaged", book.path, origin)
		}
		book.keys[origin] = key
	}
	return book, nil
}

func (b *originBook) count() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.records)
}

func (b *originBook) key(origin string) (ed25519.PublicKey, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	key, ok := b.keys[origin]
	return key, ok
}

func (b *originBook) pin(origin string, key ed25519.PublicKey, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if pinned, ok := b.keys[origin]; ok {
		if pinned.Equal(key) {
			return nil
		}
		return errKeyChanged
	}
	b.records[origin] = originRecord{Key: base64.RawURLEncoding.EncodeToString(key), LinkedAt: now, LastSeen: now}
	b.keys[origin] = key
	if err := b.saveLocked(); err != nil {
		delete(b.records, origin)
		delete(b.keys, origin)
		return err
	}
	return nil
}

func (b *originBook) repin(origin string, old, key ed25519.PublicKey, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	record, ok := b.records[origin]
	if !ok || !b.keys[origin].Equal(old) {
		return errKeyChanged
	}
	previous := record
	record.Key, record.RelinkedAt, record.LastSeen = base64.RawURLEncoding.EncodeToString(key), now, now
	b.records[origin] = record
	b.keys[origin] = key
	if err := b.saveLocked(); err != nil {
		b.records[origin] = previous
		b.keys[origin] = old
		return err
	}
	return nil
}

func (b *originBook) seen(origin string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	record, ok := b.records[origin]
	if !ok || now.Sub(record.LastSeen) < lastSeenStep {
		return
	}
	record.LastSeen = now
	b.records[origin] = record
	_ = b.saveLocked()
}

func (b *originBook) saveLocked() error {
	raw, err := json.MarshalIndent(b.records, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(b.path, raw)
}

func writeFileAtomic(path string, raw []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func fetchRelayKey(ctx context.Context, origin string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+origin+push.RelayKeyPath, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := push.RelayKeyClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", push.RelayKeyPath, response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, maxKeyDocument))
}
