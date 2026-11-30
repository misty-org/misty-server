package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	diskBlobMetaSuffix = ".meta"
	diskBlobTempDir    = ".tmp"
	BlobRoutePattern   = "/blobs/{token}"
)

var diskBlobPrefixes = []string{"avatars", "library"}

var errDiskBlobMismatch = errors.New("the uploaded object does not match what was signed")

type diskBlobMeta struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	MIME   string `json:"mime,omitempty"`
}

type blobGrant struct {
	Method   string `json:"m"`
	Key      string `json:"k"`
	Expires  int64  `json:"e"`
	Size     int64  `json:"s,omitempty"`
	SHA256   string `json:"h,omitempty"`
	MIME     string `json:"t,omitempty"`
	Filename string `json:"f,omitempty"`
}

type DiskLibraryObjectStore struct {
	dir       string
	publicAPI string
	key       []byte
}

func NewDiskLibraryObjectStore(dir, publicAPIURL string, signingKey []byte) (*DiskLibraryObjectStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("the blob folder is required")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if len(signingKey) == 0 {
		signingKey = make([]byte, 32)
		if _, err := rand.Read(signingKey); err != nil {
			return nil, err
		}
	}
	if len(signingKey) < 32 {
		return nil, errors.New("the blob signing key must be at least 32 bytes")
	}
	return &DiskLibraryObjectStore{dir: absolute, publicAPI: strings.TrimRight(strings.TrimSpace(publicAPIURL), "/"), key: signingKey}, nil
}

func (s *DiskLibraryObjectStore) objectPath(key string) (string, error) {
	if !libraryObjectKeyPattern.MatchString(key) {
		return "", ErrLibraryObjectNotFound
	}
	return filepath.Join(s.dir, filepath.FromSlash(key)), nil
}

func (s *DiskLibraryObjectStore) Health(_ context.Context) error {
	if err := os.MkdirAll(filepath.Join(s.dir, diskBlobTempDir), 0o700); err != nil {
		return err
	}
	probe, err := os.CreateTemp(filepath.Join(s.dir, diskBlobTempDir), "health-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	return os.Remove(name)
}

func writeFileAtomically(dir, target string, write func(*os.File) error) error {
	temp, err := os.CreateTemp(dir, "blob-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := write(temp); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return os.Rename(name, target)
}

func (s *DiskLibraryObjectStore) Put(_ context.Context, key string, body io.Reader, metadata LibraryObjectMetadata) error {
	target, err := s.objectPath(key)
	if err != nil || metadata.ByteSize < 1 || !sha256Pattern.MatchString(metadata.SHA256) {
		return errors.New("invalid Library object constraints")
	}
	temp := filepath.Join(s.dir, diskBlobTempDir)
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return err
	}
	if err := writeFileAtomically(temp, target, func(file *os.File) error {
		digest := sha256.New()
		written, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(body, metadata.ByteSize+1))
		if err != nil {
			return err
		}
		if written != metadata.ByteSize || hex.EncodeToString(digest.Sum(nil)) != metadata.SHA256 {
			return errDiskBlobMismatch
		}
		return nil
	}); err != nil {
		return err
	}
	raw, err := json.Marshal(diskBlobMeta{Size: metadata.ByteSize, SHA256: metadata.SHA256, MIME: metadata.MIMEType})
	if err != nil {
		return err
	}
	return writeFileAtomically(temp, target+diskBlobMetaSuffix, func(file *os.File) error {
		_, err := file.Write(raw)
		return err
	})
}

func (s *DiskLibraryObjectStore) meta(path string) (LibraryObjectMetadata, error) {
	raw, err := os.ReadFile(path + diskBlobMetaSuffix)
	if errors.Is(err, fs.ErrNotExist) {
		return LibraryObjectMetadata{}, ErrLibraryObjectNotFound
	}
	if err != nil {
		return LibraryObjectMetadata{}, err
	}
	var meta diskBlobMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return LibraryObjectMetadata{}, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return LibraryObjectMetadata{}, ErrLibraryObjectNotFound
	}
	if err != nil {
		return LibraryObjectMetadata{}, err
	}
	if info.Size() != meta.Size {
		return LibraryObjectMetadata{ByteSize: info.Size(), MIMEType: meta.MIME}, nil
	}
	return LibraryObjectMetadata{ByteSize: meta.Size, SHA256: meta.SHA256, MIMEType: meta.MIME}, nil
}

func (s *DiskLibraryObjectStore) Head(_ context.Context, key string) (LibraryObjectMetadata, error) {
	path, err := s.objectPath(key)
	if err != nil {
		return LibraryObjectMetadata{}, err
	}
	return s.meta(path)
}

func (s *DiskLibraryObjectStore) Open(_ context.Context, key string) (io.ReadCloser, LibraryObjectMetadata, error) {
	path, err := s.objectPath(key)
	if err != nil {
		return nil, LibraryObjectMetadata{}, err
	}
	metadata, err := s.meta(path)
	if err != nil {
		return nil, LibraryObjectMetadata{}, err
	}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, LibraryObjectMetadata{}, ErrLibraryObjectNotFound
	}
	if err != nil {
		return nil, LibraryObjectMetadata{}, err
	}
	return file, metadata, nil
}

func (s *DiskLibraryObjectStore) Delete(_ context.Context, key string) error {
	path, err := s.objectPath(key)
	if err != nil {
		return nil
	}
	for _, name := range []string{path + diskBlobMetaSuffix, path} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *DiskLibraryObjectStore) List(_ context.Context, prefix, cursor string, limit int) (LibraryObjectPage, error) {
	if limit < 1 || limit > 1000 {
		limit = 250
	}
	entries := []LibraryObjectEntry{}
	for _, folder := range diskBlobPrefixes {
		if !strings.HasPrefix(folder+"/", prefix) && !strings.HasPrefix(prefix, folder+"/") {
			continue
		}
		files, err := os.ReadDir(filepath.Join(s.dir, folder))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return LibraryObjectPage{}, err
		}
		for _, file := range files {
			key := folder + "/" + file.Name()
			if file.IsDir() || strings.HasSuffix(file.Name(), diskBlobMetaSuffix) || !libraryObjectKeyPattern.MatchString(key) ||
				!strings.HasPrefix(key, prefix) || key <= cursor {
				continue
			}
			info, err := file.Info()
			if err != nil {
				continue
			}
			entries = append(entries, LibraryObjectEntry{Key: key, ByteSize: info.Size(), LastModified: info.ModTime().UTC()})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
	page := LibraryObjectPage{Objects: entries}
	if len(entries) > limit {
		page.Objects = entries[:limit]
	}
	if len(entries) >= limit {
		page.NextCursor = page.Objects[len(page.Objects)-1].Key
	}
	return page, nil
}

type requestOriginKey struct{}

func requestOrigin(r *http.Request) string {
	if r == nil || r.Host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func RequestOriginMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestOriginKey{}, requestOrigin(r))))
	})
}

func (s *DiskLibraryObjectStore) baseURL(ctx context.Context) (string, error) {
	if s.publicAPI != "" {
		return s.publicAPI, nil
	}
	if origin, _ := ctx.Value(requestOriginKey{}).(string); origin != "" {
		return origin + "/v1", nil
	}
	return "", ErrLibraryDirectTransferUnavailable
}

func (s *DiskLibraryObjectStore) sign(grant blobGrant) (string, error) {
	raw, err := json.Marshal(grant)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *DiskLibraryObjectStore) verify(token, method string) (blobGrant, bool) {
	payload, signature, found := strings.Cut(token, ".")
	if !found {
		return blobGrant{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return blobGrant{}, false
	}
	sum, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return blobGrant{}, false
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(raw)
	if !hmac.Equal(sum, mac.Sum(nil)) {
		return blobGrant{}, false
	}
	var grant blobGrant
	if json.Unmarshal(raw, &grant) != nil || grant.Method != method || time.Now().Unix() > grant.Expires ||
		!libraryObjectKeyPattern.MatchString(grant.Key) {
		return blobGrant{}, false
	}
	return grant, true
}

func (s *DiskLibraryObjectStore) PresignPut(ctx context.Context, key string, metadata LibraryObjectMetadata, ttl time.Duration) (PresignedTransfer, error) {
	if !libraryObjectKeyPattern.MatchString(key) || metadata.ByteSize < 1 || !sha256Pattern.MatchString(metadata.SHA256) {
		return PresignedTransfer{}, errors.New("invalid Library object constraints")
	}
	ttl, err := validatePresignTTL(ttl)
	if err != nil {
		return PresignedTransfer{}, err
	}
	base, err := s.baseURL(ctx)
	if err != nil {
		return PresignedTransfer{}, err
	}
	expires := time.Now().Add(ttl).UTC()
	token, err := s.sign(blobGrant{Method: http.MethodPut, Key: key, Expires: expires.Unix(),
		Size: metadata.ByteSize, SHA256: metadata.SHA256, MIME: metadata.MIMEType})
	if err != nil {
		return PresignedTransfer{}, err
	}
	headers := map[string]string{}
	if metadata.MIMEType != "" {
		headers["Content-Type"] = metadata.MIMEType
	}
	return PresignedTransfer{URL: base + "/blobs/" + token, Method: http.MethodPut, Headers: headers, ExpiresAt: expires}, nil
}

func (s *DiskLibraryObjectStore) PresignGet(ctx context.Context, key, filename string, ttl time.Duration) (PresignedDownload, error) {
	if !libraryObjectKeyPattern.MatchString(key) {
		return PresignedDownload{}, ErrLibraryObjectNotFound
	}
	ttl, err := validatePresignTTL(ttl)
	if err != nil {
		return PresignedDownload{}, err
	}
	base, err := s.baseURL(ctx)
	if err != nil {
		return PresignedDownload{}, err
	}
	expires := time.Now().Add(ttl).UTC()
	token, err := s.sign(blobGrant{Method: http.MethodGet, Key: key, Expires: expires.Unix(), Filename: filename})
	if err != nil {
		return PresignedDownload{}, err
	}
	return PresignedDownload{URL: base + "/blobs/" + token, ExpiresAt: expires, Filename: sanitizeLibraryFilename(filename)}, nil
}

func (s *DiskLibraryObjectStore) ServeBlob() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method := r.Method
		if method == http.MethodHead {
			method = http.MethodGet
		}
		grant, ok := s.verify(chi.URLParam(r, "token"), method)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
			return
		}
		if method == http.MethodPut {
			s.receiveBlob(w, r, grant)
			return
		}
		path, err := s.objectPath(grant.Key)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		metadata, err := s.meta(path)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		file, err := os.Open(path)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		contentType := metadata.MIMEType
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if grant.Filename != "" {
			w.Header().Set("Content-Disposition", safeContentDisposition(grant.Filename))
		}
		http.ServeContent(w, r, "", info.ModTime(), file)
	}
}

func (s *DiskLibraryObjectStore) receiveBlob(w http.ResponseWriter, r *http.Request, grant blobGrant) {
	if r.ContentLength >= 0 && r.ContentLength != grant.Size {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "upload_mismatch"})
		return
	}
	body := http.MaxBytesReader(w, r.Body, grant.Size+1)
	err := s.Put(r.Context(), grant.Key, body, LibraryObjectMetadata{ByteSize: grant.Size, SHA256: grant.SHA256, MIMEType: grant.MIME})
	if errors.Is(err, errDiskBlobMismatch) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "upload_mismatch"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
		return
	}
	w.WriteHeader(http.StatusOK)
}
