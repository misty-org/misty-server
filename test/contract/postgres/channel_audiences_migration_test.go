package db

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

const migrationsFolder = "../../../internal/platform/db/migrations"

type migrationFile struct {
	version int64
	up      string
}

func migrationsThrough(t *testing.T, through int64) []migrationFile {
	t.Helper()
	entries, err := os.ReadDir(migrationsFolder)
	if err != nil {
		t.Fatal(err)
	}
	out := []migrationFile{}
	for _, entry := range entries {
		number, _, ok := strings.Cut(entry.Name(), "_")
		if !ok || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		version, err := strconv.ParseInt(number, 10, 64)
		if err != nil || version > through {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(migrationsFolder, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(raw), "-- +goose Down")
		out = append(out, migrationFile{version: version, up: up})
	}
	slices.SortFunc(out, func(a, b migrationFile) int { return int(a.version - b.version) })
	return out
}

func applyMigrations(conn *sql.DB, files []migrationFile, after int64) error {
	for _, file := range files {
		if file.version <= after {
			continue
		}
		tx, err := conn.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(file.up); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", file.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %d: %w", file.version, err)
		}
	}
	return nil
}

func freshDatabase(t *testing.T) *sql.DB {
	t.Helper()
	database := openTestDatabase(t)
	name := fmt.Sprintf("misty_test_migration_%d", time.Now().UnixNano())
	if _, err := database.Conn.Exec(`CREATE DATABASE ` + name + ` TEMPLATE template0`); err != nil {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			t.Skip("the test role may not create databases; run misty server test --isolated")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := database.Conn.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`); err != nil {
			t.Errorf("dropping %s: %v", name, err)
		}
	})
	fields := strings.Fields(database.DSN)
	for index, field := range fields {
		if strings.HasPrefix(field, "dbname=") {
			fields[index] = "dbname=" + name
		}
	}
	conn, err := sql.Open("postgres", strings.Join(fields, " "))
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

const channelAudiencesSeed = `
SELECT set_config('app.rls_mode', 'service', true);
INSERT INTO users (id, email, password_hash, license_id, username) VALUES
 ('u_owner','owner@example.com','x','lic_owner','owner'),
 ('u_ana','ana@example.com','x','lic_ana','anaana'),
 ('u_bo','bo@example.com','x','lic_bo','bobo'),
 ('u_cy','cy@example.com','x','lic_cy','cycy');
INSERT INTO licenses (id, user_id) VALUES ('lic_owner','u_owner'),('lic_ana','u_ana'),('lic_bo','u_bo'),('lic_cy','u_cy');
INSERT INTO security_domains (id, kind, owner_user_id, space_id) VALUES ('sd_old','space','u_owner','s_old');
INSERT INTO spaces (id, owner_user_id, name, security_domain_id) VALUES ('s_old','u_owner','Old Space','sd_old');
INSERT INTO space_members (space_id, user_id, role) VALUES ('s_old','u_owner','owner'),('s_old','u_ana','member'),('s_old','u_cy','member');
INSERT INTO space_roles (space_id, name, position, is_default, permissions) VALUES
 ('s_old','everyone',0,true,ARRAY['messages.read','messages.write']),
 ('s_old','Helpers',1,false,ARRAY['messages.read']);
INSERT INTO space_channel_categories (id, space_id, name) VALUES ('cat_old','s_old','Chats');
INSERT INTO space_agents (space_id, agent_id, owner_user_id, visibility, agent_name) VALUES ('s_old','agent_old','u_ana','private','Scout');
UPDATE space_agents SET visibility='private' WHERE agent_id='agent_old';
INSERT INTO space_conversations (id, space_id, title, created_by_user_id, kind, visible_to_space, agent_id, direct_key, category_id, position) VALUES
 ('c_text','s_old','general','u_owner','text',true,NULL,NULL,'cat_old',0),
 ('c_agent','s_old','scout','u_ana','agent',true,'agent_old',NULL,'cat_old',1),
 ('c_both','s_old','cy','u_ana','dm',false,NULL,'u_ana:u_cy','cat_old',3),
 ('c_left','s_old','bo','u_ana','dm',false,NULL,'u_ana:u_bo','cat_old',4),
 ('c_empty','s_old','owner','u_owner','dm',false,NULL,'u_ana:u_owner',NULL,5);
DELETE FROM space_conversation_members WHERE conversation_id IN ('c_both','c_left','c_empty');
INSERT INTO space_conversation_members (conversation_id, user_id) VALUES ('c_both','u_ana'),('c_both','u_cy'),('c_left','u_ana');
INSERT INTO space_conversation_members (conversation_id, user_id)
 SELECT c.id, m.user_id FROM space_conversations c JOIN space_members m ON m.space_id=c.space_id WHERE c.visible_to_space
 ON CONFLICT DO NOTHING;
INSERT INTO space_memory_files (id, space_id, channel_id, owner_handle, name, updated_by) VALUES
 ('mem_space','s_old','','','SPACE.md','u_ana'),
 ('mem_agent','s_old','c_agent','anaana','MEMORY.md','u_ana'),
 ('mem_gone','s_old','c_empty','owner','MEMORY.md','u_owner');
`

func TestChannelAudiencesMigrationConvertsExistingSpaces(t *testing.T) {
	const before, audiences, through = 20280829100000, 20280830000000, 20280830200000
	files := migrationsThrough(t, through)
	if !slices.ContainsFunc(files, func(f migrationFile) bool { return f.version == audiences }) {
		t.Fatal("the channel audiences migration is missing")
	}
	conn := freshDatabase(t)
	if err := applyMigrations(conn, migrationsThrough(t, before), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(channelAudiencesSeed); err != nil {
		t.Fatalf("seeding the schema before step 3: %v", err)
	}

	if _, err := conn.Exec(`SELECT set_config('app.rls_mode','service',false);
		INSERT INTO space_conversations (id, space_id, title, created_by_user_id, kind, visible_to_space)
		VALUES ('c_hidden','s_old','hidden','u_owner','text',false)`); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(conn, files, before); err == nil || !strings.Contains(err.Error(), "private channels that are no direct message") {
		t.Fatalf("a private channel that is no direct message got through the migration: %v", err)
	}
	if _, err := conn.Exec(`DELETE FROM space_conversations WHERE id='c_hidden'`); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(conn, files, before); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`SELECT set_config('app.rls_mode','service',false)`); err != nil {
		t.Fatal(err)
	}

	type channel struct {
		kind, audience, leftUser, directKey, category string
		visible, left                                 bool
		position                                      int
	}
	channels := map[string]channel{}
	rows, err := conn.Query(`SELECT id,kind,audience,visible_to_space,COALESCE(left_user_id,''),left_at IS NOT NULL,
		COALESCE(direct_key,''),COALESCE(category_id,''),position FROM space_conversations WHERE space_id='s_old'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var c channel
		if err := rows.Scan(&id, &c.kind, &c.audience, &c.visible, &c.leftUser, &c.left, &c.directKey, &c.category, &c.position); err != nil {
			t.Fatal(err)
		}
		channels[id] = c
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	want := map[string]channel{
		"c_text":  {kind: "text", audience: "space", visible: true, category: "cat_old", position: 0},
		"c_agent": {kind: "agent", audience: "space", visible: true, category: "cat_old", position: 1},
		"c_both":  {kind: "text", audience: "direct", directKey: "u_ana:u_cy"},
		"c_left":  {kind: "text", audience: "direct", leftUser: "u_bo", left: true},
	}
	if len(channels) != len(want) {
		t.Fatalf("channels after the migration = %#v, want %#v", channels, want)
	}
	for id, expected := range want {
		if channels[id] != expected {
			t.Fatalf("%s after the migration = %#v, want %#v", id, channels[id], expected)
		}
	}

	placements := map[string]string{}
	rows, err = conn.Query(`SELECT conversation_id||'/'||user_id,COALESCE(category_id,'')||'@'||position
		FROM space_conversation_members WHERE conversation_id IN ('c_both','c_left')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var who, where string
		if err := rows.Scan(&who, &where); err != nil {
			t.Fatal(err)
		}
		placements[who] = where
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	wantPlacements := map[string]string{"c_both/u_ana": "cat_old@3", "c_both/u_cy": "cat_old@3", "c_left/u_ana": "cat_old@4"}
	if fmt.Sprint(placements) != fmt.Sprint(wantPlacements) {
		t.Fatalf("each member's placement = %v, want %v", placements, wantPlacements)
	}

	var everyone, helpers []string
	if err := conn.QueryRow(`SELECT permissions FROM space_roles WHERE space_id='s_old' AND is_default`).Scan(pq.Array(&everyone)); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT permissions FROM space_roles WHERE space_id='s_old' AND NOT is_default`).Scan(pq.Array(&helpers)); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(everyone) != "[messages.read messages.write channels.create_single direct.start]" {
		t.Fatalf("everyone's permissions = %v", everyone)
	}
	if fmt.Sprint(helpers) != "[messages.read]" {
		t.Fatalf("another role's permissions changed: %v", helpers)
	}

	var visibility string
	if err := conn.QueryRow(`SELECT visibility FROM space_agents WHERE agent_id='agent_old'`).Scan(&visibility); err != nil || visibility != "public" {
		t.Fatalf("the private agent behind a Space channel = %q, %v", visibility, err)
	}

	memory := map[string]string{}
	rows, err = conn.Query(`SELECT id,COALESCE(channel_id,'(space)') FROM space_memory_files WHERE space_id='s_old'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, channelID string
		if err := rows.Scan(&id, &channelID); err != nil {
			t.Fatal(err)
		}
		memory[id] = channelID
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(memory) != fmt.Sprint(map[string]string{"mem_agent": "c_agent", "mem_space": "(space)"}) {
		t.Fatalf("memory after the migrations = %v", memory)
	}
	if _, err := conn.Exec(`DELETE FROM space_conversations WHERE id='c_agent'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := conn.QueryRow(`SELECT count(*) FROM space_memory_files WHERE id='mem_agent'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("a deleted channel's memory = %d rows, %v", left, err)
	}
}
