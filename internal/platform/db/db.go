package db

import (
	"cmp"
	"context"
	"database/sql"
	"embed"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/security"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

type Database struct {
	Conn *sql.DB
	// direct holds the few connections that must reach Postgres itself: a lock lives as long as its connection, which a pool
	// in between would hand to someone else.
	direct    *sql.DB
	DSN       string
	eventsMu  sync.Mutex
	events    *accountEventHub
	workersMu sync.Mutex
	workers   *workerEventHub

	atRestOnce sync.Once
	atRest     *security.AtRest
	atRestErr  error

	confirmedSessions remembered
}

// GetDSN reaches Postgres itself.
func (db *Database) GetDSN() string {
	if db.DSN != "" {
		return db.DSN
	}
	return dsnTo(config.Getenv("DB_HOST"), config.Getenv("DB_PORT"))
}

// poolDSN reaches the pool that all copies of the server share, such as PgBouncer, when there is one.
func (db *Database) poolDSN() string {
	host := strings.TrimSpace(config.Getenv("DB_POOL_HOST"))
	if host == "" || db.DSN != "" {
		return db.GetDSN()
	}
	return dsnTo(host, cmp.Or(strings.TrimSpace(config.Getenv("DB_POOL_PORT")), "6432"))
}

func dsnTo(host, port string) string {
	user := config.Getenv("DB_USER")
	password := config.Getenv("DB_PASSWORD")
	name := config.Getenv("DB_NAME")

	sslmode := DatabaseSSLMode(host)

	return fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		quoteDSNValue(host), quoteDSNValue(port), quoteDSNValue(user), quoteDSNValue(password), quoteDSNValue(name), sslmode,
	)
}

func quoteDSNValue(value string) string {
	return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(value) + "'"
}

func DatabaseSSLMode(host string) string {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "/") || strings.EqualFold(host, "localhost") || strings.EqualFold(host, "postgres") {
		return "disable"
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.IsLoopback() {
		return "disable"
	}
	return "require"
}

const (
	defaultDBMaxOpenConns = 50
	minDBMaxOpenConns     = 5
	maxDBMaxOpenConns     = 200
	defaultDBMaxIdleConns = 25
)

func ConnectionPoolSettingsFromEnv() (maxOpen, maxIdle int, err error) {
	maxOpen = defaultDBMaxOpenConns
	if raw := strings.TrimSpace(config.Getenv("DB_MAX_OPEN_CONNS")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < minDBMaxOpenConns || parsed > maxDBMaxOpenConns {
			return 0, 0, fmt.Errorf("DB_MAX_OPEN_CONNS must be an integer between %d and %d, not %q",
				minDBMaxOpenConns, maxDBMaxOpenConns, raw)
		}
		maxOpen = parsed
	}
	maxIdle = min(defaultDBMaxIdleConns, maxOpen)
	if raw := strings.TrimSpace(config.Getenv("DB_MAX_IDLE_CONNS")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 0 {
			return 0, 0, fmt.Errorf("DB_MAX_IDLE_CONNS must be a non-negative integer, not %q", raw)
		}
		maxIdle = min(parsed, maxOpen)
	}
	return maxOpen, maxIdle, nil
}

func (db *Database) Start() error {
	maxOpen, maxIdle, err := ConnectionPoolSettingsFromEnv()
	if err != nil {
		return err
	}
	connector, err := newConnector(db.poolDSN())
	if err != nil {
		log.Println("Failed to open database:", err)
		return err
	}
	direct, err := newConnector(db.GetDSN())
	if err != nil {
		return err
	}
	conn := sql.OpenDB(connector)

	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		log.Println("Failed to connect to database:", err)
		return err
	}
	configureConnectionPool(conn, maxOpen, maxIdle)
	warnIfRoleBypassesRLS(conn)

	db.Conn = conn
	db.direct = sql.OpenDB(direct)
	db.direct.SetMaxIdleConns(2)
	db.direct.SetConnMaxIdleTime(time.Minute)
	if err := db.CheckSchemaVersion(); err != nil {
		return err
	}
	return nil
}

func configureConnectionPool(conn *sql.DB, maxOpen, maxIdle int) {
	conn.SetMaxOpenConns(maxOpen)
	conn.SetMaxIdleConns(maxIdle)
	conn.SetConnMaxLifetime(15 * time.Minute)
	conn.SetConnMaxIdleTime(5 * time.Minute)
}

func (db *Database) CheckSchemaVersion() error {
	expected, err := LatestMigrationVersion()
	if err != nil {
		return fmt.Errorf("determine expected schema version: %w", err)
	}
	var applied int64
	if err := db.Conn.QueryRow(
		`SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version WHERE is_applied = true`,
	).Scan(&applied); err != nil {
		return fmt.Errorf(
			"read applied schema version (run misty server goose up if migrations have never been applied): %w", err,
		)
	}
	if applied < expected {
		return fmt.Errorf(
			"database schema is out of date: applied migration %d, latest migration is %d — run misty server goose up",
			applied, expected,
		)
	}
	return nil
}

func LatestMigrationVersion() (int64, error) {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return 0, err
	}
	var latest int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		underscoreIndex := strings.Index(entry.Name(), "_")
		if underscoreIndex <= 0 {
			continue
		}
		version, err := strconv.ParseInt(entry.Name()[:underscoreIndex], 10, 64)
		if err != nil {
			continue
		}
		if version > latest {
			latest = version
		}
	}
	if latest == 0 {
		return 0, fmt.Errorf("no migration files found")
	}
	return latest, nil
}

func (db *Database) Stop() {
	db.workersMu.Lock()
	if db.workers != nil {
		_ = db.workers.listener.Close()
		db.workers = nil
	}
	db.workersMu.Unlock()
	db.eventsMu.Lock()
	if db.events != nil {
		_ = db.events.listener.Close()
		db.events = nil
	}
	db.eventsMu.Unlock()
	for _, conn := range []*sql.DB{db.Conn, db.direct} {
		if conn != nil {
			_ = conn.Close()
		}
	}
}

// OwnConnection is a connection to Postgres itself that stays the caller's until closed.
func (db *Database) OwnConnection(ctx context.Context) (*sql.Conn, error) {
	if db.direct == nil {
		return db.Conn.Conn(ctx)
	}
	return db.direct.Conn(ctx)
}

func warnIfRoleBypassesRLS(conn *sql.DB) {
	var role string
	var bypassesRLS bool
	err := conn.QueryRow(`
		SELECT rolname, rolsuper OR rolbypassrls
		FROM pg_roles
		WHERE rolname = current_user
	`).Scan(&role, &bypassesRLS)
	if err != nil {
		log.Println("Failed to inspect database role RLS settings:", err)
		return
	}
	if bypassesRLS {
		log.Printf("WARNING: database role %q bypasses row-level security; use a non-superuser role without BYPASSRLS in production", role)
	}
}
