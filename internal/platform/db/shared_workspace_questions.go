package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	maxSharedQuestionRequestID = 128
	maxSharedQuestionAnswerLen = 65536
	maxSharedPlainQuestions    = 20
)

var (
	ErrSharedSenderOffline       = errors.New("the sender's computer is offline")
	ErrSharedTeammateAnswersOff  = errors.New("only the sender can answer questions in this workspace")
	ErrSharedOnlySenderCanAnswer = errors.New("only the sender can answer this request")
	ErrSharedAnswerSecret        = errors.New("answers cannot contain secrets or credentials")
)

// SharedAlreadyAnsweredError is returned when another person already won the atomic answer race.
type SharedAlreadyAnsweredError struct {
	AnsweredByUserID string
	AnsweredByName   string
}

func (e *SharedAlreadyAnsweredError) Error() string {
	name := strings.TrimSpace(e.AnsweredByName)
	if name == "" {
		name = "someone else"
	}
	return fmt.Sprintf("Already answered by %s.", name)
}

// SharedQuestionAnswer records the winning answer for one plain agent question on a shared turn.
type SharedQuestionAnswer struct {
	RequestID        string          `json:"request_id"`
	AnsweredByUserID string          `json:"answered_by_user_id"`
	AnsweredByName   string          `json:"answered_by_name,omitempty"`
	Answer           json.RawMessage `json:"answer"`
	DeliveredAt      *time.Time      `json:"delivered_at,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
}

// Strict fail-closed patterns for plain-question classification.
// Permissions, approvals, destructive actions, plans, payments, and secrets MUST stay with the sender.
var (
	restrictedQuestionActionPattern = regexp.MustCompile(
		`(?i)\b(` +
			`permission|permissions|approve|approved|approval|approvals|authorize|authorization|` +
			`sudo|bypass|allow[\s_-]?tool|allow[\s_-]?once|allow[\s_-]?always|allow[\s_-]?thread|` +
			`grant[\s_-]+(?:access|permission|folder)|elevate|root[\s_-]+access|` +
			`delete|deletion|force[\s_-]+push|git[\s_-]+push|push|deploy|publish|` +
			`plan|proposed[\s_-]?plan|approve[\s_-]?plan|keep[\s_-]?planning|review[\s_-]?plan|` +
			`payment|payments|billing|purchase|credit[\s_-]?card|bank[\s_-]?account|transfer[\s_-]?funds` +
			`)\b|rm\s+-rf`,
	)
	restrictedQuestionSecretPattern = regexp.MustCompile(
		`(?i)\b(` +
			`secret|secrets|password|passwords|passphrase|passphrases|` +
			`token|tokens|api[\s_-]?key|api[\s_-]?keys|apikey|apikeys|` +
			`otp|2fa|mfa|totp|one[\s_-]?time[\s_-]?code|verification[\s_-]?code|` +
			`ssh[\s_-]?key|ssh[\s_-]?keys|private[\s_-]?key|private[\s_-]?keys|` +
			`signing[\s_-]?key|master[\s_-]?key|encryption[\s_-]?key|` +
			`recovery[\s_-]?key|recovery[\s_-]?code|backup[\s_-]?code|` +
			`credential|credentials|client[\s_-]?secret|session[\s_-]?cookie|cookie|cookies|` +
			`jwt|pem|pkcs|bearer` +
			`)\b|\.env\b`,
	)
	answerSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{8,}`),
		regexp.MustCompile(`sk-(?:proj-|live-|test-)?[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
		regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
		regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		regexp.MustCompile(`AIza[0-9A-Za-z_-]{30,}`),
		regexp.MustCompile(`whsec_[A-Za-z0-9]{16,}`),
		regexp.MustCompile(`rk_(?:live|test)_[A-Za-z0-9]{16,}`),
		regexp.MustCompile(`mrp_[A-Za-z0-9_-]{16,}`),
		regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
		regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{16,}`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
		regexp.MustCompile(`(?i)\b(?:PASSWORD|PASSWD|PASSPHRASE|SECRET|API_KEY|APIKEY|ACCESS_TOKEN|REFRESH_TOKEN|AUTH_TOKEN|PRIVATE_KEY|CLIENT_SECRET|AWS_SECRET_ACCESS_KEY|OPENAI_API_KEY|ANTHROPIC_API_KEY|GITHUB_TOKEN|STRIPE_KEY)\s*[:=]\s*\S{4,}`),
	}
)

type plainQuestionOption struct {
	Label       string  `json:"label"`
	Description *string `json:"description"`
	Preview     *string `json:"preview"`
}

type plainQuestionEntry struct {
	ID       string                `json:"id"`
	Header   *string               `json:"header"`
	Question string                `json:"question"`
	Options  []plainQuestionOption `json:"options"`
}

func isRestrictedQuestionText(s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	return restrictedQuestionActionPattern.MatchString(s) || restrictedQuestionSecretPattern.MatchString(s)
}

func containsSecretText(s string) bool {
	for _, pat := range answerSecretPatterns {
		if pat.MatchString(s) {
			return true
		}
	}
	return false
}

// ContainsSecretInJSONValue inspects strings inside a decoded JSON answer for credential/secret patterns.
func ContainsSecretInJSONValue(v any) bool {
	switch typed := v.(type) {
	case string:
		return containsSecretText(typed)
	case []any:
		for _, item := range typed {
			if ContainsSecretInJSONValue(item) {
				return true
			}
		}
	case map[string]any:
		for k, val := range typed {
			if containsSecretText(k) || ContainsSecretInJSONValue(val) {
				return true
			}
		}
	}
	return false
}

// IsPlainQuestionItem validates a single decoded turn item strictly.
// Only open, unanswered `input_request` items with well-formed, non-sensitive questions return true.
func IsPlainQuestionItem(rawItem map[string]any, expectedRequestID string) ([]plainQuestionEntry, bool) {
	if rawItem == nil {
		return nil, false
	}
	itemType, _ := rawItem["type"].(string)
	if itemType != "input_request" {
		return nil, false
	}
	reqID, _ := rawItem["requestId"].(string)
	reqID = strings.TrimSpace(reqID)
	if reqID == "" || len(reqID) > maxSharedQuestionRequestID {
		return nil, false
	}
	if expectedRequestID != "" && reqID != expectedRequestID {
		return nil, false
	}
	status, _ := rawItem["status"].(string)
	switch status {
	case "pending", "running", "waiting":
	default:
		return nil, false
	}
	if answersVal, exists := rawItem["answers"]; exists && answersVal != nil {
		return nil, false
	}
	rawQuestions, ok := rawItem["questions"]
	if !ok || rawQuestions == nil {
		return nil, false
	}
	encodedQuestions, err := json.Marshal(rawQuestions)
	if err != nil {
		return nil, false
	}
	var questions []plainQuestionEntry
	if err := json.Unmarshal(encodedQuestions, &questions); err != nil {
		return nil, false
	}
	if len(questions) == 0 || len(questions) > maxSharedPlainQuestions {
		return nil, false
	}
	// Also verify raw entries are objects with string `question` so malformed entries fail closed.
	rawSlice, ok := rawQuestions.([]any)
	if !ok || len(rawSlice) != len(questions) {
		return nil, false
	}
	for i, q := range questions {
		qMap, ok := rawSlice[i].(map[string]any)
		if !ok {
			return nil, false
		}
		if _, hasQ := qMap["question"].(string); !hasQ {
			return nil, false
		}
		if strings.TrimSpace(q.Question) == "" {
			return nil, false
		}
		if isRestrictedQuestionText(q.Question) || isRestrictedQuestionText(q.ID) {
			return nil, false
		}
		if q.Header != nil && isRestrictedQuestionText(*q.Header) {
			return nil, false
		}
		if rawOpts, hasOpts := qMap["options"]; hasOpts && rawOpts != nil {
			optSlice, ok := rawOpts.([]any)
			if !ok {
				return nil, false
			}
			for _, rawOpt := range optSlice {
				optMap, ok := rawOpt.(map[string]any)
				if !ok {
					return nil, false
				}
				label, ok := optMap["label"].(string)
				if !ok || strings.TrimSpace(label) == "" {
					return nil, false
				}
			}
		}
		for _, opt := range q.Options {
			if isRestrictedQuestionText(opt.Label) {
				return nil, false
			}
			if opt.Description != nil && isRestrictedQuestionText(*opt.Description) {
				return nil, false
			}
			if opt.Preview != nil && isRestrictedQuestionText(*opt.Preview) {
				return nil, false
			}
		}
	}
	return questions, true
}
