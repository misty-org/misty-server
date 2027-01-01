package db

import (
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/agentrules"
)

// TeamEnvEvent tells Space members that team environment settings (policy, skills, MCP servers, or model guide) changed.
const TeamEnvEvent = "team_env"

// TeamPlainPolicyPage is the history page identifier for Space-wide plain-language approval policies.
const TeamPlainPolicyPage = "plain_policy"

var (
	ErrTeamEnvSecretRejected = errors.New("credentials and secret values cannot be synced in Space team settings")
	ErrTeamEnvDuplicate      = errors.New("a team item with that identifier already exists in this Space")
	ErrTeamEnvLimit          = errors.New("this Space has reached the maximum number of team items")
)

const (
	maxTeamSkillsPerSpace     = 100
	maxTeamMcpServersPerSpace = 100
	maxTeamSkillFiles         = 32
	maxTeamSkillMarkdownBytes = 256 << 10
	maxTeamSkillFilesBytes    = 512 << 10
	maxTeamModelGuideBytes    = 32 << 10
	maxTeamPolicyRules        = 200
	maxTeamPolicyRuleRunes    = 500
	maxTeamPolicyTextRunes    = 4000
	maxTeamSummaryRunes       = 280
)

var (
	teamSkillSlugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	teamVersionRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	teamEnvKeyRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	teamHeaderKeyRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	teamShellPipeRe   = regexp.MustCompile(`(?i)\b(curl|wget)\b[^\n|]{0,200}\|\s*(sh|bash|zsh|pwsh|powershell|python3?)\b`)
	teamShellWrapRe   = regexp.MustCompile(`(?i)^(sh|bash|zsh|cmd|powershell|pwsh)(\.exe)?$`)
	teamHiddenBidiRe  = regexp.MustCompile("[\u200B-\u200F\u202A-\u202E\u2060-\u206F\uFEFF]")
	teamBinaryExtRe   = regexp.MustCompile(`(?i)\.(exe|dll|so|dylib|bin|wasm|msi|dmg|pkg|appimage|elf|class|jar|pyc|pyo)$`)
	teamSecretRegexes = []*regexp.Regexp{
		regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{12,}`),
		regexp.MustCompile(`\b(?:sk_live|rk_live|pk_live)_[A-Za-z0-9]{12,}`),
		regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|glpat-|xox[abprs]-)[A-Za-z0-9_-]{10,}`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}\b`),
		regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`),
		regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret[_-]?key|access[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|password|passwd)\s*[:=]\s*['"]?[A-Za-z0-9._~+/=-]{8,}`),
	}
	teamSecretQueryKeys = map[string]bool{
		"api_key": true, "apikey": true, "key": true, "token": true,
		"access_token": true, "auth_token": true, "secret": true,
		"client_secret": true, "password": true, "passwd": true,
	}
)

// TeamPlainPolicy holds Space-wide plain-language approval rules.
// Notice there is intentionally no AlwaysAllow field: Space policies only layer restrictions
// (Ask first / Never allow) plus Environment and Notes on top of each member's personal policy,
// so the stricter rule always wins and a Space rule can never weaken personal Never allow rules
// or hardcoded guardrails.
type TeamPlainPolicy struct {
	Environment string   `json:"environment"`
	AskFirst    []string `json:"ask_first"`
	NeverAllow  []string `json:"never_allow"`
	Notes       string   `json:"notes"`
}

type SpaceTeamApprovalPolicy struct {
	SpaceID       string          `json:"space_id"`
	Revision      int64           `json:"revision"`
	CanEdit       bool            `json:"can_edit"`
	PlainPolicy   TeamPlainPolicy `json:"plain_policy"`
	Summary       string          `json:"summary"`
	UpdatedBy     string          `json:"updated_by"`
	UpdatedByName string          `json:"updated_by_name"`
	UpdatedAt     *time.Time      `json:"updated_at,omitempty"`
}

type SpacePermissionHistoryEntry struct {
	ID            string           `json:"id"`
	SpaceID       string           `json:"space_id"`
	Page          string           `json:"page"`
	Revision      int64            `json:"revision"`
	Rules         json.RawMessage  `json:"rules"`
	PlainPolicy   *TeamPlainPolicy `json:"plain_policy,omitempty"`
	Summary       string           `json:"summary"`
	UpdatedBy     string           `json:"updated_by"`
	UpdatedByName string           `json:"updated_by_name"`
	CreatedAt     time.Time        `json:"created_at"`
}

type RestorePermissionHistoryResult struct {
	Page       string                      `json:"page"`
	Document   *PagePermit                 `json:"document,omitempty"`
	Policy     *SpaceTeamApprovalPolicy    `json:"policy,omitempty"`
	HistoryRow SpacePermissionHistoryEntry `json:"history_entry"`
}

type TeamSkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type SpaceTeamSkill struct {
	ID              string          `json:"id"`
	SpaceID         string          `json:"space_id"`
	Slug            string          `json:"slug"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Version         string          `json:"version"`
	ContentMarkdown string          `json:"content_markdown"`
	Files           []TeamSkillFile `json:"files"`
	Enabled         bool            `json:"enabled"`
	UpdatedBy       string          `json:"updated_by"`
	UpdatedByName   string          `json:"updated_by_name"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type SpaceTeamSkillInput struct {
	Slug            string          `json:"slug"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Version         string          `json:"version"`
	ContentMarkdown string          `json:"content_markdown"`
	Files           []TeamSkillFile `json:"files"`
	Enabled         *bool           `json:"enabled"`
}

type SpaceTeamMcpServer struct {
	ID            string    `json:"id"`
	SpaceID       string    `json:"space_id"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Transport     string    `json:"transport"`
	Command       string    `json:"command"`
	Args          []string  `json:"args"`
	URL           string    `json:"url"`
	EnvKeys       []string  `json:"env_keys"`
	HeadersKeys   []string  `json:"headers_keys"`
	DisabledTools []string  `json:"disabled_tools"`
	Enabled       bool      `json:"enabled"`
	UpdatedBy     string    `json:"updated_by"`
	UpdatedByName string    `json:"updated_by_name"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type SpaceTeamMcpServerInput struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Transport     string   `json:"transport"`
	Command       string   `json:"command"`
	Args          []string `json:"args"`
	URL           string   `json:"url"`
	EnvKeys       []string `json:"env_keys"`
	HeadersKeys   []string `json:"headers_keys"`
	DisabledTools []string `json:"disabled_tools"`
	Enabled       *bool    `json:"enabled"`
}

type SpaceTeamModelGuide struct {
	SpaceID       string     `json:"space_id"`
	Revision      int64      `json:"revision"`
	CanEdit       bool       `json:"can_edit"`
	Content       string     `json:"content"`
	UpdatedBy     string     `json:"updated_by"`
	UpdatedByName string     `json:"updated_by_name"`
	UpdatedAt     *time.Time `json:"updated_at,omitempty"`
}

type SpaceTeamEnvironment struct {
	SpaceID        string                  `json:"space_id"`
	CanEdit        bool                    `json:"can_edit"`
	ApprovalPolicy SpaceTeamApprovalPolicy `json:"approval_policy"`
	Skills         []SpaceTeamSkill        `json:"skills"`
	McpServers     []SpaceTeamMcpServer    `json:"mcp_servers"`
	ModelGuide     SpaceTeamModelGuide     `json:"model_guide"`
}

func canManageTeamEnv(access *memberAccess) bool {
	return access.owner ||
		access.base.Has(PermissionAdministrator) ||
		access.base.Has(PermissionAgentRulesManage)
}

func containsSecretMaterial(text string) bool {
	if text == "" {
		return false
	}
	for _, re := range teamSecretRegexes {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func hasDisallowedControlChars(text string, allowNewline bool) bool {
	for _, r := range text {
		if r == 0 {
			return true
		}
		if r < 0x20 || r == 0x7f {
			if allowNewline && (r == '\n' || r == '\r' || r == '\t') {
				continue
			}
			return true
		}
	}
	return false
}

func isValidHistoryPage(page string) bool {
	if page == TeamPlainPolicyPage {
		return true
	}
	p, ok := agentrules.FindPage(page)
	return ok && p.Space
}

func isPrivateOrLocalHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(host, ".")))
	if h == "" || h == "localhost" || h == "0.0.0.0" || h == "::1" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}
