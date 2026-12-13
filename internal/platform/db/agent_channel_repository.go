package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

const (
	maxRepositoryURLBytes    = 2048
	maxRepositoryBranchBytes = 255
)

var (
	ErrChannelRepositoryInUse = errors.New("the channel's threads already work in its repository")

	repositoryCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	repositoryScpPattern    = regexp.MustCompile(`^(?:([A-Za-z0-9._~-]+)@)?([A-Za-z0-9][A-Za-z0-9.-]*):(.+)$`)
	repositoryUserPattern   = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	repositoryHostPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
)

type ChannelRepository struct {
	URL           string
	DefaultBranch string
}

type repositoryRemote struct {
	host string
	path string
}

func plainRepositoryText(value string, most int) bool {
	if value == "" || len(value) > most || strings.HasPrefix(value, "-") || strings.Contains(value, "::") {
		return false
	}
	for _, r := range value {
		if r <= ' ' || r == 0x7f || r == '\\' || r == '%' {
			return false
		}
	}
	return true
}

func parseRepositoryURL(raw string) (repositoryRemote, bool) {
	if !plainRepositoryText(raw, maxRepositoryURLBytes) {
		return repositoryRemote{}, false
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" ||
			strings.Contains(raw, "#") {
			return repositoryRemote{}, false
		}
		switch strings.ToLower(parsed.Scheme) {
		case "https":
			if parsed.User != nil {
				return repositoryRemote{}, false
			}
		case "ssh":
			if parsed.User != nil {
				if _, hasPassword := parsed.User.Password(); hasPassword || !repositoryUserPattern.MatchString(parsed.User.Username()) {
					return repositoryRemote{}, false
				}
			}
		default:
			return repositoryRemote{}, false
		}
		host := parsed.Hostname()
		if !repositoryHost(host) || strings.Contains(parsed.Host, "@") {
			return repositoryRemote{}, false
		}
		path := strings.Trim(parsed.Path, "/")
		if path == "" || strings.HasPrefix(path, "-") {
			return repositoryRemote{}, false
		}
		return repositoryRemote{host: strings.ToLower(host), path: path}, true
	}
	match := repositoryScpPattern.FindStringSubmatch(raw)
	if match == nil || len(match[2]) < 2 || !repositoryHost(match[2]) {
		return repositoryRemote{}, false
	}
	path := strings.TrimPrefix(strings.Trim(match[3], "/"), "~/")
	if path == "" || strings.HasPrefix(path, "-") || strings.HasPrefix(match[3], ":") {
		return repositoryRemote{}, false
	}
	return repositoryRemote{host: strings.ToLower(match[2]), path: path}, true
}

func repositoryHost(host string) bool {
	return host != "" && len(host) <= 253 && !strings.HasPrefix(host, "-") && !strings.HasPrefix(host, ".") &&
		repositoryHostPattern.MatchString(host)
}

func NormalizeRepositoryURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if _, ok := parseRepositoryURL(raw); !ok {
		return "", ErrSpaceInvalid
	}
	return raw, nil
}

func RepositoryRemoteKey(raw string) string {
	remote, ok := parseRepositoryURL(strings.TrimSpace(raw))
	if !ok {
		return ""
	}
	path := strings.TrimSuffix(strings.TrimRight(remote.path, "/"), ".git")
	return remote.host + "/" + strings.TrimRight(path, "/")
}

func NormalizeRepositoryBranch(raw string) (string, error) {
	branch := strings.TrimSpace(raw)
	if branch == "" {
		return "", nil
	}
	fine := plainRepositoryText(branch, maxRepositoryBranchBytes) &&
		!strings.ContainsAny(branch, "~^:?*[") && !strings.Contains(branch, "..") && !strings.Contains(branch, "@{") &&
		!strings.Contains(branch, "//") && !strings.HasPrefix(branch, "/") && !strings.HasSuffix(branch, "/") &&
		!strings.HasSuffix(branch, ".") && !strings.HasSuffix(branch, ".lock") && branch != "@"
	for _, part := range strings.Split(branch, "/") {
		fine = fine && !strings.HasPrefix(part, ".")
	}
	if !fine {
		return "", ErrSpaceInvalid
	}
	return branch, nil
}

func NormalizeChannelRepository(in ChannelRepository) (ChannelRepository, error) {
	if strings.TrimSpace(in.URL) == "" {
		if strings.TrimSpace(in.DefaultBranch) != "" {
			return ChannelRepository{}, ErrSpaceInvalid
		}
		return ChannelRepository{}, nil
	}
	repositoryURL, err := NormalizeRepositoryURL(in.URL)
	if err != nil {
		return ChannelRepository{}, err
	}
	branch, err := NormalizeRepositoryBranch(in.DefaultBranch)
	if err != nil {
		return ChannelRepository{}, err
	}
	return ChannelRepository{URL: repositoryURL, DefaultBranch: branch}, nil
}

func fillChannelRepositoryTx(ctx context.Context, tx *sql.Tx, conversation *SpaceConversation) error {
	conversation.RepositoryURL, conversation.RepositoryDefaultBranch, conversation.RepositoryKey = nil, nil, ""
	if conversation.Kind != ChannelKindAgent {
		return nil
	}
	var repositoryURL, branch sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT repository_url,repository_default_branch FROM space_conversations WHERE id=$1`,
		conversation.ID).Scan(&repositoryURL, &branch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || !repositoryURL.Valid {
		return err
	}
	conversation.RepositoryURL = &repositoryURL.String
	conversation.RepositoryKey = RepositoryRemoteKey(repositoryURL.String)
	if branch.Valid {
		conversation.RepositoryDefaultBranch = &branch.String
	}
	return nil
}

func setChannelRepositoryTx(ctx context.Context, tx *sql.Tx, conversationID string, repository ChannelRepository) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_conversations SET repository_url=NULLIF($2,''),repository_default_branch=NULLIF($3,''),
		updated_at=now() WHERE id=$1`, conversationID, repository.URL, repository.DefaultBranch)
	return err
}

func (db *Database) SetSpaceChannelRepository(ctx context.Context, userID, spaceID, conversationID string, in ChannelRepository) (*SpaceConversation, error) {
	repository, err := NormalizeChannelRepository(in)
	if err != nil {
		return nil, err
	}
	var out *SpaceConversation
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var kind, audience string
		var current, currentBranch sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT kind,audience,repository_url,repository_default_branch FROM space_conversations
			WHERE id=$1 AND space_id=$2 FOR UPDATE`, conversationID, spaceID).Scan(&kind, &audience, &current, &currentBranch)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		permissions, _, err := channelPermissionsForTx(ctx, tx, access, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		if !permissions.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		if kind != ChannelKindAgent {
			return ErrSpaceInvalid
		}
		if current.String != repository.URL {
			var inUse bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_agent_thread_manifests m
				JOIN space_agent_threads t ON t.id=m.thread_id WHERE t.channel_id=$1)`, conversationID).Scan(&inUse); err != nil {
				return err
			}
			if inUse {
				return ErrChannelRepositoryInUse
			}
		}
		if current.String != repository.URL || currentBranch.String != repository.DefaultBranch {
			if err := setChannelRepositoryTx(ctx, tx, conversationID, repository); err != nil {
				return err
			}
			if rolesApply(audience) {
				if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID,
					map[string]any{"conversation_id": conversationID, "repository_url": repository.URL,
						"repository_default_branch": repository.DefaultBranch}); err != nil {
					return err
				}
			} else if err := recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID); err != nil {
				return err
			}
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		return err
	})
	return out, err
}

type manifestBase struct {
	Base *struct {
		Commit    string  `json:"commit"`
		Branch    *string `json:"branch"`
		RemoteKey string  `json:"remote_key"`
	} `json:"base"`
}

func checkedManifestBase(repositoryURL sql.NullString, body []byte) error {
	var manifest manifestBase
	if err := json.Unmarshal(body, &manifest); err != nil {
		return ErrSpaceInvalid
	}
	if !repositoryURL.Valid {
		if manifest.Base != nil {
			return ErrSpaceInvalid
		}
		return nil
	}
	base := manifest.Base
	if base == nil || !repositoryCommitPattern.MatchString(base.Commit) {
		return ErrSpaceInvalid
	}
	if base.RemoteKey != "" && base.RemoteKey != RepositoryRemoteKey(repositoryURL.String) {
		return ErrSpaceInvalid
	}
	if base.Branch != nil {
		if branch, err := NormalizeRepositoryBranch(*base.Branch); err != nil || branch != *base.Branch {
			return ErrSpaceInvalid
		}
	}
	return nil
}

func agentThreadManifestBaseTx(ctx context.Context, tx *sql.Tx, conversationID string, body []byte) error {
	var repositoryURL sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT repository_url FROM space_conversations WHERE id=$1`, conversationID).
		Scan(&repositoryURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	}
	return checkedManifestBase(repositoryURL, body)
}
