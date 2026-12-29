package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/email"
	"github.com/misty-org/misty-server/internal/platform/serverenv"
)

const (
	defaultReleaseCheckURL = "https://api.github.com/repos/misty-org/misty-server/releases/latest"
	defaultSecretsDir      = "/run/misty/secrets"
	statusBackupPrefix     = "misty/"
	statusBackupMaxAge     = 26 * time.Hour
	statusBackupCacheTTL   = 10 * time.Minute
	statusUpdateSuccessTTL = time.Hour
	statusUpdateErrorTTL   = 5 * time.Minute
)

type ServerHealthPartStatus struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type ServerBackupsStatus struct {
	LastAt string `json:"last_at"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type ServerUpdateStatus struct {
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	CheckedAt string `json:"checked_at"`
}

type ServerStatusSnapshot struct {
	Version   string                   `json:"version"`
	StartedAt string                   `json:"started_at"`
	Health    []ServerHealthPartStatus `json:"health"`
	Backups   ServerBackupsStatus      `json:"backups"`
	Update    ServerUpdateStatus       `json:"update"`
}

type ServerStatusDeps struct {
	Database     *db.Database
	LibraryStore LibraryObjectStore
	Version      func() string
	StartedAt    time.Time
	HTTPClient   *http.Client
	UpdateURL    string
	TunnelURL    string
	SecretsDir   string
	Now          func() time.Time
}

type ServerStatusService struct {
	database     *db.Database
	libraryStore LibraryObjectStore
	version      func() string
	startedAt    time.Time
	httpClient   *http.Client
	updateURL    string
	tunnelURL    string
	secretsDir   string
	now          func() time.Time

	updateMu        sync.Mutex
	cachedUpdate    ServerUpdateStatus
	updateExpiresAt time.Time

	backupMu        sync.Mutex
	cachedBackup    ServerBackupsStatus
	backupExpiresAt time.Time
}

func NewServerStatusService(deps ServerStatusDeps) *ServerStatusService {
	started := deps.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	client := deps.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	secretsDir := deps.SecretsDir
	if secretsDir == "" {
		secretsDir = defaultSecretsDir
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	updateURL := strings.TrimSpace(deps.UpdateURL)
	if updateURL == "" && !testing.Testing() {
		updateURL = defaultReleaseCheckURL
	}
	versionFn := deps.Version
	if versionFn == nil {
		versionFn = func() string { return "development" }
	}
	return &ServerStatusService{
		database: deps.Database, libraryStore: deps.LibraryStore, version: versionFn,
		startedAt: started.UTC(), httpClient: client, updateURL: updateURL,
		tunnelURL: strings.TrimSpace(deps.TunnelURL), secretsDir: secretsDir, now: nowFn,
	}
}

func (s *ServerStatusService) Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		userID, ok := requireHumanOwner(w, r, s.database)
		if !ok {
			return
		}
		if s.database == nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		owner, err := s.database.IsServerOwner(r.Context(), userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !owner {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "not_server_owner"})
			return
		}
		writeJSON(w, http.StatusOK, s.Snapshot(r.Context(), r))
	}
}

func (s *ServerStatusService) Snapshot(parent context.Context, r *http.Request) ServerStatusSnapshot {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	version := strings.TrimSpace(s.version())
	if version == "" {
		version = "development"
	}
	return ServerStatusSnapshot{
		Version:   version,
		StartedAt: s.startedAt.UTC().Format(time.RFC3339),
		Health: []ServerHealthPartStatus{
			s.checkDatabase(ctx),
			s.checkStorage(ctx),
			s.checkTunnel(ctx, r),
			s.checkCalls(ctx),
			s.checkEmail(),
		},
		Backups: s.checkBackups(ctx),
		Update:  s.checkUpdate(ctx, version),
	}
}

func (s *ServerStatusService) checkDatabase(ctx context.Context) ServerHealthPartStatus {
	if s.database == nil || s.database.Conn == nil {
		return ServerHealthPartStatus{ID: "database", Detail: "Database is not connected."}
	}
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.database.Conn.PingContext(pingCtx); err != nil {
		return ServerHealthPartStatus{ID: "database", Detail: "Database did not answer."}
	}
	return ServerHealthPartStatus{ID: "database", OK: true}
}

func (s *ServerStatusService) checkStorage(ctx context.Context) ServerHealthPartStatus {
	if s.libraryStore == nil {
		return ServerHealthPartStatus{ID: "storage", Detail: "File storage is not configured."}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.libraryStore.Health(checkCtx); err != nil {
		return ServerHealthPartStatus{ID: "storage", Detail: "File storage could not be reached."}
	}
	return ServerHealthPartStatus{ID: "storage", OK: true}
}

func (s *ServerStatusService) checkTunnel(ctx context.Context, r *http.Request) ServerHealthPartStatus {
	rawURL := strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL"))
	parsed, err := url.Parse(rawURL)
	prod := strings.EqualFold(strings.TrimSpace(config.Getenv("MISTY_ENVIRONMENT")), "production")
	if err != nil || parsed.Host == "" || (prod && parsed.Scheme != "https") {
		return ServerHealthPartStatus{ID: "tunnel", Detail: "Public server address is not configured."}
	}
	probeURL := s.tunnelURL
	if probeURL == "" && !testing.Testing() {
		if prod {
			probeURL = "http://cloudflared:20241/ready"
		} else {
			probeURL = "http://tunnel:20241/ready"
		}
	}
	if probeURL == "" {
		return ServerHealthPartStatus{ID: "tunnel", OK: true}
	}
	status, err := s.probeHTTP(ctx, probeURL, 1500*time.Millisecond)
	if err != nil {
		if (r != nil && strings.TrimSpace(r.Header.Get("CF-Ray")) != "") || (!prod && s.tunnelURL == "") {
			return ServerHealthPartStatus{ID: "tunnel", OK: true}
		}
		return ServerHealthPartStatus{ID: "tunnel", Detail: "Tunnel did not answer."}
	}
	if status >= 200 && status < 300 {
		return ServerHealthPartStatus{ID: "tunnel", OK: true}
	}
	return ServerHealthPartStatus{ID: "tunnel", Detail: "Tunnel is not connected."}
}

func (s *ServerStatusService) checkCalls(ctx context.Context) ServerHealthPartStatus {
	adminURL := strings.TrimSpace(config.Getenv("LIVEKIT_ADMIN_URL"))
	if adminURL == "" || strings.TrimSpace(config.Getenv("LIVEKIT_URL")) == "" ||
		strings.TrimSpace(config.Getenv("LIVEKIT_API_KEY")) == "" ||
		strings.TrimSpace(config.Getenv("LIVEKIT_API_SECRET")) == "" {
		return ServerHealthPartStatus{ID: "calls", Detail: "Calls service is not configured."}
	}
	status, err := s.probeHTTP(ctx, strings.TrimRight(adminURL, "/")+"/", 2*time.Second)
	if err != nil {
		return ServerHealthPartStatus{ID: "calls", Detail: "Calls server did not answer."}
	}
	if status >= 500 {
		return ServerHealthPartStatus{ID: "calls", Detail: "Calls server returned an error."}
	}
	return ServerHealthPartStatus{ID: "calls", OK: true}
}

func (s *ServerStatusService) probeHTTP(ctx context.Context, target string, timeout time.Duration) (int, error) {
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func (s *ServerStatusService) checkEmail() ServerHealthPartStatus {
	switch strings.TrimSpace(config.Getenv("MISTY_EMAIL")) {
	case "off":
		return ServerHealthPartStatus{ID: "email", OK: true, Detail: "Off"}
	case "on":
		if _, err := email.FromEnv(); err != nil {
			return ServerHealthPartStatus{ID: "email", Detail: "Email settings are incomplete."}
		}
		return ServerHealthPartStatus{ID: "email", OK: true}
	default:
		return ServerHealthPartStatus{ID: "email", Detail: "Email setting is invalid."}
	}
}

func (s *ServerStatusService) checkBackups(ctx context.Context) ServerBackupsStatus {
	var backupAlert *db.ServerAlert
	if s.database != nil && s.database.Conn != nil {
		if alerts, err := s.database.OpenServerAlerts(ctx); err == nil {
			for i := range alerts {
				if alerts[i].Probe == "backups" {
					backupAlert = &alerts[i]
					break
				}
			}
		}
	}
	if status, ok := s.checkBackupBucket(ctx, backupAlert); ok {
		return status
	}
	if backupAlert != nil {
		return ServerBackupsStatus{LastAt: parseBackupAlertTime(backupAlert.Detail), Detail: backupAlert.Detail}
	}
	return ServerBackupsStatus{OK: true}
}

func (s *ServerStatusService) checkBackupBucket(ctx context.Context, alert *db.ServerAlert) (ServerBackupsStatus, bool) {
	access, errA := readTrimmedFile(filepath.Join(s.secretsDir, "backup", "r2-access-key"))
	secret, errS := readTrimmedFile(filepath.Join(s.secretsDir, "backup", "r2-secret-key"))
	endpoint, host := strings.TrimSpace(config.Getenv("R2_ENDPOINT")), strings.TrimSpace(config.Getenv("MISTY_URL"))
	if errA != nil || errS != nil || access == "" || secret == "" || endpoint == "" || host == "" {
		return ServerBackupsStatus{}, false
	}
	now := s.now()
	s.backupMu.Lock()
	if now.Before(s.backupExpiresAt) {
		cached := s.cachedBackup
		s.backupMu.Unlock()
		return cached, true
	}
	s.backupMu.Unlock()

	parsed, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil || parsed.Host == "" {
		return ServerBackupsStatus{Detail: "Backup storage endpoint is invalid."}, true
	}
	client, err := minio.NewCore(parsed.Host, &minio.Options{
		Creds: credentials.NewStaticV4(access, secret, ""), Secure: parsed.Scheme == "https",
		Region: "auto", BucketLookup: minio.BucketLookupPath, MaxRetries: 1,
	})
	if err != nil {
		return ServerBackupsStatus{Detail: "Backup storage could not be reached."}, true
	}
	listCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	newest, fetchOwner := time.Time{}, false
	bucket := serverenv.ResourceNames(host).BackupBucket
	for obj := range client.ListObjectsIter(listCtx, bucket, minio.ListObjectsOptions{Prefix: statusBackupPrefix, Recursive: true, FetchOwner: &fetchOwner}) {
		if obj.Err != nil {
			return ServerBackupsStatus{Detail: "Backup storage could not be listed."}, true
		}
		name := strings.TrimSuffix(strings.TrimPrefix(obj.Key, statusBackupPrefix), ".dump.age")
		if at, parseErr := time.Parse("2006-01-02T15-04-05Z", name); parseErr == nil && at.After(newest) {
			newest = at
		}
	}
	if listCtx.Err() != nil {
		return ServerBackupsStatus{Detail: "Backup storage timed out."}, true
	}
	var result ServerBackupsStatus
	switch {
	case !newest.IsZero():
		result.LastAt = newest.UTC().Format(time.RFC3339)
		if now.Sub(newest) < statusBackupMaxAge {
			result.OK = true
		} else {
			result.Detail = "No backup in the last 26 hours."
		}
	case alert != nil:
		result.Detail = alert.Detail
	case now.Sub(s.startedAt) < statusBackupMaxAge:
		result.OK = true
	default:
		result.Detail = "No backup has been made yet."
	}
	s.backupMu.Lock()
	s.cachedBackup, s.backupExpiresAt = result, now.Add(statusBackupCacheTTL)
	s.backupMu.Unlock()
	return result, true
}

func (s *ServerStatusService) checkUpdate(ctx context.Context, currentVersion string) ServerUpdateStatus {
	if s.updateURL == "" {
		return ServerUpdateStatus{}
	}
	now := s.now()
	s.updateMu.Lock()
	if now.Before(s.updateExpiresAt) {
		cached := s.cachedUpdate
		s.updateMu.Unlock()
		cached.Available = isNewerServerVersion(currentVersion, cached.Latest)
		return cached
	}
	s.updateMu.Unlock()

	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	result, ttl := ServerUpdateStatus{CheckedAt: now.UTC().Format(time.RFC3339)}, statusUpdateErrorTTL
	if req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, s.updateURL, nil); err == nil {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "misty-server")
		if resp, err := s.httpClient.Do(req); err == nil {
			var payload struct {
				TagName string `json:"tag_name"`
			}
			bodyErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && bodyErr == nil {
				if tag := strings.TrimSpace(payload.TagName); isValidReleaseTag(tag) {
					result.Latest, result.Available = tag, isNewerServerVersion(currentVersion, tag)
				}
				ttl = statusUpdateSuccessTTL
			} else if resp.StatusCode == http.StatusNotFound {
				ttl = statusUpdateSuccessTTL
			}
		}
	}
	s.updateMu.Lock()
	s.cachedUpdate, s.updateExpiresAt = result, now.Add(ttl)
	s.updateMu.Unlock()
	return result
}

func readTrimmedFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func parseBackupAlertTime(detail string) string {
	_, rest, ok := strings.Cut(detail, "The newest backup is from ")
	if !ok {
		return ""
	}
	stamp, _, _ := strings.Cut(rest, ".")
	if parsed, err := time.Parse(time.RFC1123, strings.TrimSpace(stamp)); err == nil {
		return parsed.UTC().Format(time.RFC3339)
	}
	return ""
}

func isValidReleaseTag(tag string) bool {
	if tag == "" || len(tag) > 64 {
		return false
	}
	for _, r := range tag {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '.' && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func parseSemverTriplet(raw string) ([3]int, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	trimmed, _, _ = strings.Cut(trimmed, "-")
	trimmed, _, _ = strings.Cut(trimmed, "+")
	parts := strings.Split(trimmed, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if part == "" || err != nil || n < 0 {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func isNewerServerVersion(current, latest string) bool {
	current, latest = strings.TrimSpace(current), strings.TrimSpace(latest)
	if latest == "" || current == "" || current == "development" || current == latest {
		return false
	}
	curVer, curOK := parseSemverTriplet(current)
	latVer, latOK := parseSemverTriplet(latest)
	if curOK && latOK {
		for i := range 3 {
			if latVer[i] != curVer[i] {
				return latVer[i] > curVer[i]
			}
		}
		return false
	}
	return true
}
