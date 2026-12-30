package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ── TEAM-10: Space Team MCP Servers (non-secret metadata only) ──────────────

func validateTeamMcpServerInput(in SpaceTeamMcpServerInput) (SpaceTeamMcpServer, []byte, []byte, []byte, []byte, error) {
	name := strings.TrimSpace(in.Name)
	if utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 128 || hasDisallowedControlChars(name, false) {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	description := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(description) > 1000 || hasDisallowedControlChars(description, true) {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	if containsSecretMaterial(name) || containsSecretMaterial(description) {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport != "stdio" && transport != "http" && transport != "sse" {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}

	var command, remoteURL string
	args := []string{}
	if transport == "stdio" {
		command = strings.TrimSpace(in.Command)
		if command == "" || len(command) > 512 || strings.HasPrefix(command, "-") || hasDisallowedControlChars(command, false) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		if containsSecretMaterial(command) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
		}
		if len(in.Args) > 64 {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		baseCmd := path.Base(strings.ReplaceAll(command, "\\", "/"))
		for _, rawArg := range in.Args {
			arg := strings.TrimSpace(rawArg)
			if len(arg) > 1024 || hasDisallowedControlChars(arg, false) {
				return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
			}
			if containsSecretMaterial(arg) {
				return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
			}
			if teamShellWrapRe.MatchString(baseCmd) && (arg == "-c" || arg == "/c" || strings.EqualFold(arg, "-command")) {
				return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
			}
			args = append(args, arg)
		}
		if teamShellPipeRe.MatchString(strings.Join(args, " ")) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
	} else {
		remoteURL = strings.TrimSpace(in.URL)
		if remoteURL == "" || len(remoteURL) > 2048 || hasDisallowedControlChars(remoteURL, false) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		if containsSecretMaterial(remoteURL) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
		}
		parsed, err := url.Parse(remoteURL)
		if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		if parsed.User != nil {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
		}
		for qKey := range parsed.Query() {
			if teamSecretQueryKeys[strings.ToLower(strings.TrimSpace(qKey))] {
				return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
			}
		}
		if isPrivateOrLocalHost(parsed.Hostname()) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
	}

	// Strictly validate env key NAMES and header key NAMES only — values are rejected!
	envKeys := make([]string, 0, len(in.EnvKeys))
	if len(in.EnvKeys) > 64 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	seenEnv := map[string]struct{}{}
	for _, rawKey := range in.EnvKeys {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			continue
		}
		if strings.ContainsAny(k, "=:\t \n\r") || containsSecretMaterial(k) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
		}
		if !teamEnvKeyRe.MatchString(k) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		if _, dup := seenEnv[k]; dup {
			continue
		}
		seenEnv[k] = struct{}{}
		envKeys = append(envKeys, k)
	}

	headersKeys := make([]string, 0, len(in.HeadersKeys))
	if len(in.HeadersKeys) > 64 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	seenHeader := map[string]struct{}{}
	for _, rawKey := range in.HeadersKeys {
		k := strings.TrimSpace(rawKey)
		if k == "" {
			continue
		}
		if strings.ContainsAny(k, "=:\t \n\r") || containsSecretMaterial(k) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
		}
		if !teamHeaderKeyRe.MatchString(k) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		lower := strings.ToLower(k)
		if _, dup := seenHeader[lower]; dup {
			continue
		}
		seenHeader[lower] = struct{}{}
		headersKeys = append(headersKeys, k)
	}

	disabledTools := make([]string, 0, len(in.DisabledTools))
	if len(in.DisabledTools) > 256 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	seenTool := map[string]struct{}{}
	for _, rawTool := range in.DisabledTools {
		t := strings.TrimSpace(rawTool)
		if t == "" {
			continue
		}
		if len(t) > 256 || hasDisallowedControlChars(t, false) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
		}
		if containsSecretMaterial(t) {
			return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrTeamEnvSecretRejected
		}
		if _, dup := seenTool[t]; dup {
			continue
		}
		seenTool[t] = struct{}{}
		disabledTools = append(disabledTools, t)
	}

	argsJSON, err := json.Marshal(args)
	if err != nil || len(argsJSON) > 16384 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	envJSON, err := json.Marshal(envKeys)
	if err != nil || len(envJSON) > 8192 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	headersJSON, err := json.Marshal(headersKeys)
	if err != nil || len(headersJSON) > 8192 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	disabledJSON, err := json.Marshal(disabledTools)
	if err != nil || len(disabledJSON) > 16384 {
		return SpaceTeamMcpServer{}, nil, nil, nil, nil, ErrSpaceInvalid
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return SpaceTeamMcpServer{
		Name:          name,
		Description:   description,
		Transport:     transport,
		Command:       command,
		Args:          args,
		URL:           remoteURL,
		EnvKeys:       envKeys,
		HeadersKeys:   headersKeys,
		DisabledTools: disabledTools,
		Enabled:       enabled,
	}, argsJSON, envJSON, headersJSON, disabledJSON, nil
}

func listSpaceTeamMcpServersTx(ctx context.Context, tx *sql.Tx, spaceID string) ([]SpaceTeamMcpServer, error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.id, m.space_id, m.name, m.description, m.transport,
		m.command, m.args_json, m.url, m.env_keys_json, m.headers_keys_json, m.disabled_tools_json,
		m.enabled, COALESCE(m.updated_by,''), COALESCE(u.username,''), m.created_at, m.updated_at
		FROM space_team_mcp_servers m LEFT JOIN users u ON u.id=m.updated_by
		WHERE m.space_id=$1
		ORDER BY lower(m.name) ASC`, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpaceTeamMcpServer{}
	for rows.Next() {
		var item SpaceTeamMcpServer
		var argsRaw, envRaw, hdrRaw, disRaw []byte
		if err := rows.Scan(
			&item.ID, &item.SpaceID, &item.Name, &item.Description, &item.Transport,
			&item.Command, &argsRaw, &item.URL, &envRaw, &hdrRaw, &disRaw,
			&item.Enabled, &item.UpdatedBy, &item.UpdatedByName, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(argsRaw, &item.Args)
		_ = json.Unmarshal(envRaw, &item.EnvKeys)
		_ = json.Unmarshal(hdrRaw, &item.HeadersKeys)
		_ = json.Unmarshal(disRaw, &item.DisabledTools)
		if item.Args == nil {
			item.Args = []string{}
		}
		if item.EnvKeys == nil {
			item.EnvKeys = []string{}
		}
		if item.HeadersKeys == nil {
			item.HeadersKeys = []string{}
		}
		if item.DisabledTools == nil {
			item.DisabledTools = []string{}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (db *Database) ListSpaceTeamMcpServers(ctx context.Context, userID, spaceID string) ([]SpaceTeamMcpServer, bool, error) {
	var servers []SpaceTeamMcpServer
	var canEdit bool
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		canEdit = canManageTeamEnv(access)
		servers, err = listSpaceTeamMcpServersTx(ctx, tx, spaceID)
		return err
	})
	return servers, canEdit, err
}

func (db *Database) CreateSpaceTeamMcpServer(ctx context.Context, userID, spaceID string, in SpaceTeamMcpServerInput) (*SpaceTeamMcpServer, error) {
	clean, argsJSON, envJSON, hdrJSON, disJSON, err := validateTeamMcpServerInput(in)
	if err != nil {
		return nil, err
	}
	var out SpaceTeamMcpServer
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		count, err := countedTx(ctx, tx, `SELECT count(*) FROM space_team_mcp_servers WHERE space_id=$1`, spaceID)
		if err != nil {
			return err
		}
		if count >= maxTeamMcpServersPerSpace {
			return ErrTeamEnvLimit
		}
		id := "tmcp_" + uuid.NewString()
		err = tx.QueryRowContext(ctx, `INSERT INTO space_team_mcp_servers(
				id, space_id, name, description, transport, command, args_json, url,
				env_keys_json, headers_keys_json, disabled_tools_json, enabled, updated_by
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			RETURNING created_at, updated_at`,
			id, spaceID, clean.Name, clean.Description, clean.Transport, clean.Command,
			string(argsJSON), clean.URL, string(envJSON), string(hdrJSON), string(disJSON),
			clean.Enabled, userID,
		).Scan(&clean.CreatedAt, &clean.UpdatedAt)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrTeamEnvDuplicate
			}
			return err
		}
		clean.ID = id
		clean.SpaceID = spaceID
		clean.UpdatedBy = userID
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&clean.UpdatedByName)
		out = clean
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, id, map[string]any{
			"kind": "mcp_server",
			"op":   "create",
			"name": clean.Name,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) UpdateSpaceTeamMcpServer(ctx context.Context, userID, spaceID, serverID string, in SpaceTeamMcpServerInput) (*SpaceTeamMcpServer, error) {
	serverID = strings.TrimSpace(serverID)
	if serverID == "" || len(serverID) > 128 {
		return nil, ErrSpaceInvalid
	}
	clean, argsJSON, envJSON, hdrJSON, disJSON, err := validateTeamMcpServerInput(in)
	if err != nil {
		return nil, err
	}
	var out SpaceTeamMcpServer
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		err = tx.QueryRowContext(ctx, `UPDATE space_team_mcp_servers
			SET name=$3, description=$4, transport=$5, command=$6, args_json=$7, url=$8,
				env_keys_json=$9, headers_keys_json=$10, disabled_tools_json=$11,
				enabled=$12, updated_by=$13, updated_at=now()
			WHERE id=$1 AND space_id=$2
			RETURNING created_at, updated_at`,
			serverID, spaceID, clean.Name, clean.Description, clean.Transport, clean.Command,
			string(argsJSON), clean.URL, string(envJSON), string(hdrJSON), string(disJSON),
			clean.Enabled, userID,
		).Scan(&clean.CreatedAt, &clean.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			if isUniqueViolation(err) {
				return ErrTeamEnvDuplicate
			}
			return err
		}
		clean.ID = serverID
		clean.SpaceID = spaceID
		clean.UpdatedBy = userID
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&clean.UpdatedByName)
		out = clean
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, serverID, map[string]any{
			"kind": "mcp_server",
			"op":   "update",
			"name": clean.Name,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) DeleteSpaceTeamMcpServer(ctx context.Context, userID, spaceID, serverID string) error {
	serverID = strings.TrimSpace(serverID)
	if serverID == "" || len(serverID) > 128 {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !canManageTeamEnv(access) {
			return ErrSpaceForbidden
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_team_mcp_servers WHERE id=$1 AND space_id=$2`, serverID, spaceID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, TeamEnvEvent, serverID, map[string]any{
			"kind": "mcp_server",
			"op":   "delete",
		})
		return err
	})
}
