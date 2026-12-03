package apitest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

type blobObject struct {
	data     []byte
	metadata api.LibraryObjectMetadata
	modified time.Time
}

type blobGrant struct {
	method   string
	key      string
	expires  time.Time
	metadata api.LibraryObjectMetadata
	filename string
}

type BlobStore struct {
	mu      sync.Mutex
	base    string
	objects map[string]blobObject
	grants  map[string]blobGrant
}

var errBlobMismatch = errors.New("the uploaded object does not match what was signed")

func NewBlobStore(publicAPIURL string) *BlobStore {
	return &BlobStore{base: strings.TrimRight(publicAPIURL, "/"), objects: map[string]blobObject{}, grants: map[string]blobGrant{}}
}

func (s *BlobStore) Health(context.Context) error { return nil }

func (s *BlobStore) Put(_ context.Context, key string, body io.Reader, metadata api.LibraryObjectMetadata) error {
	data, err := io.ReadAll(io.LimitReader(body, metadata.ByteSize+1))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != metadata.ByteSize || hex.EncodeToString(sum[:]) != metadata.SHA256 {
		return errBlobMismatch
	}
	s.Plant(key, data, time.Now())
	s.mu.Lock()
	object := s.objects[key]
	object.metadata = metadata
	s.objects[key] = object
	s.mu.Unlock()
	return nil
}

func (s *BlobStore) object(key string) (blobObject, api.LibraryObjectMetadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	object, ok := s.objects[key]
	if !ok {
		return blobObject{}, api.LibraryObjectMetadata{}, api.ErrLibraryObjectNotFound
	}
	metadata := object.metadata
	if int64(len(object.data)) != metadata.ByteSize {
		metadata = api.LibraryObjectMetadata{ByteSize: int64(len(object.data)), MIMEType: metadata.MIMEType}
	}
	return object, metadata, nil
}

func (s *BlobStore) Head(_ context.Context, key string) (api.LibraryObjectMetadata, error) {
	_, metadata, err := s.object(key)
	return metadata, err
}

func (s *BlobStore) Open(_ context.Context, key string) (io.ReadCloser, api.LibraryObjectMetadata, error) {
	object, metadata, err := s.object(key)
	if err != nil {
		return nil, metadata, err
	}
	return io.NopCloser(bytes.NewReader(object.data)), metadata, nil
}

func (s *BlobStore) Delete(_ context.Context, key string) error {
	s.Remove(key)
	return nil
}

func (s *BlobStore) List(_ context.Context, prefix, cursor string, limit int) (api.LibraryObjectPage, error) {
	if limit < 1 || limit > 1000 {
		limit = 250
	}
	s.mu.Lock()
	var keys []string
	for key := range s.objects {
		if strings.HasPrefix(key, prefix) && key > cursor {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	page := api.LibraryObjectPage{}
	for _, key := range keys {
		if len(page.Objects) == limit {
			break
		}
		object := s.objects[key]
		page.Objects = append(page.Objects, api.LibraryObjectEntry{Key: key, ByteSize: int64(len(object.data)), LastModified: object.modified})
	}
	s.mu.Unlock()
	if len(keys) >= limit && len(page.Objects) > 0 {
		page.NextCursor = page.Objects[len(page.Objects)-1].Key
	}
	return page, nil
}

func (s *BlobStore) grant(g blobGrant) string {
	raw := make([]byte, 24)
	_, _ = rand.Read(raw)
	token := hex.EncodeToString(raw)
	s.mu.Lock()
	s.grants[token] = g
	s.mu.Unlock()
	return s.base + "/blobs/" + token
}

func (s *BlobStore) PresignPut(_ context.Context, key string, metadata api.LibraryObjectMetadata, ttl time.Duration) (api.PresignedTransfer, error) {
	expires := time.Now().Add(ttl).UTC()
	headers := map[string]string{}
	if metadata.MIMEType != "" {
		headers["Content-Type"] = metadata.MIMEType
	}
	address := s.grant(blobGrant{method: http.MethodPut, key: key, expires: expires, metadata: metadata})
	return api.PresignedTransfer{URL: address, Method: http.MethodPut, Headers: headers, ExpiresAt: expires}, nil
}

func (s *BlobStore) PresignGet(_ context.Context, key, filename string, ttl time.Duration) (api.PresignedDownload, error) {
	expires := time.Now().Add(ttl).UTC()
	address := s.grant(blobGrant{method: http.MethodGet, key: key, expires: expires, filename: filename})
	return api.PresignedDownload{URL: address, ExpiresAt: expires, Filename: filename}, nil
}

func (s *BlobStore) Mount(router chi.Router) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut} {
		router.MethodFunc(method, "/v1/blobs/{token}", s.serve)
	}
}

func (s *BlobStore) serve(w http.ResponseWriter, r *http.Request) {
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	s.mu.Lock()
	g, ok := s.grants[chi.URLParam(r, "token")]
	s.mu.Unlock()
	if !ok || g.method != method || time.Now().After(g.expires) {
		answer(w, http.StatusForbidden, "forbidden")
		return
	}
	if method == http.MethodPut {
		if r.ContentLength >= 0 && r.ContentLength != g.metadata.ByteSize {
			answer(w, http.StatusBadRequest, "upload_mismatch")
			return
		}
		err := s.Put(r.Context(), g.key, http.MaxBytesReader(w, r.Body, g.metadata.ByteSize+1), g.metadata)
		if errors.Is(err, errBlobMismatch) {
			answer(w, http.StatusBadRequest, "upload_mismatch")
			return
		}
		if err != nil {
			answer(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	object, metadata, err := s.object(g.key)
	if err != nil {
		answer(w, http.StatusNotFound, "not_found")
		return
	}
	contentType := metadata.MIMEType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, "", object.modified, bytes.NewReader(object.data))
}

func answer(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
}

func (s *BlobStore) KeyOf(address string) string {
	token := address[strings.LastIndex(address, "/")+1:]
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grants[token].key
}

func (s *BlobStore) Plant(key string, data []byte, modified time.Time) {
	sum := sha256.Sum256(data)
	s.mu.Lock()
	s.objects[key] = blobObject{
		data:     append([]byte(nil), data...),
		metadata: api.LibraryObjectMetadata{ByteSize: int64(len(data)), SHA256: hex.EncodeToString(sum[:])},
		modified: modified.UTC(),
	}
	s.mu.Unlock()
}

func (s *BlobStore) Corrupt(key string, data []byte) {
	s.mu.Lock()
	object := s.objects[key]
	object.data = append([]byte(nil), data...)
	s.objects[key] = object
	s.mu.Unlock()
}

func (s *BlobStore) Remove(key string) {
	s.mu.Lock()
	delete(s.objects, key)
	s.mu.Unlock()
}

func (s *BlobStore) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.objects[key]
	return ok
}
