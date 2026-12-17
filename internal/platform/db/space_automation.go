package db

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	ErrScheduleChanged       = errors.New("schedule changed since review")
	ErrScheduleInvalid       = errors.New("invalid schedule expression")
	ErrWebhookNotFound       = errors.New("webhook not found")
	ErrWebhookSignature      = errors.New("invalid webhook signature")
	ErrWebhookDisabled       = errors.New("webhook is disabled")
	ErrWorkflowRunNotFound   = errors.New("workflow run not found")
	ErrWorkflowApprovalState = errors.New("workflow run is not waiting for approval")
)

type SpaceSchedule struct {
	ConfigVersion  string     `json:"config_version"`
	Target         string     `json:"target_device_id,omitempty"`
	ID             string     `json:"id"`
	SpaceID        string     `json:"space_id"`
	ConversationID string     `json:"channel_id"`
	Name           string     `json:"name"`
	Prompt         string     `json:"message"`
	Schedule       string     `json:"schedule"`
	Enabled        bool       `json:"enabled"`
	NextRunAt      *time.Time `json:"next_run_at,omitempty"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	LastStatus     string     `json:"last_status,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type SpaceScheduleInput struct {
	IfVersion      string `json:"-"`
	Target         string `json:"target_device_id,omitempty"`
	ID             string `json:"id,omitempty"`
	ConversationID string `json:"channel_id"`
	Name           string `json:"name"`
	Prompt         string `json:"message"`
	Schedule       string `json:"schedule"`
	Enabled        bool   `json:"enabled"`
}

type SpaceWebhook struct {
	Target          string          `json:"target_device_id,omitempty"`
	Filters         []WebhookFilter `json:"filters,omitempty"`
	ConfigVersion   string          `json:"config_version,omitempty"`
	ID              string          `json:"id"`
	SpaceID         string          `json:"space_id"`
	ConversationID  string          `json:"channel_id"`
	Name            string          `json:"name"`
	Secret          string          `json:"signing_key,omitempty"`
	EventTypes      []string        `json:"event_types"`
	BranchFilter    string          `json:"branch_filter,omitempty"`
	PromptTemplate  string          `json:"prompt_template"`
	Enabled         bool            `json:"enabled"`
	LastTriggeredAt *time.Time      `json:"last_triggered_at,omitempty"`
	CreatedBy       string          `json:"created_by"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type SpaceWebhookInput struct {
	Target         string          `json:"target_device_id,omitempty"`
	Filters        []WebhookFilter `json:"filters,omitempty"`
	Rotate         bool            `json:"rotate_key,omitempty"`
	IfVersion      string          `json:"-"`
	ID             string          `json:"id,omitempty"`
	ConversationID string          `json:"channel_id"`
	Name           string          `json:"name"`
	Secret         string          `json:"signing_key,omitempty"`
	EventTypes     []string        `json:"event_types"`
	BranchFilter   string          `json:"branch_filter,omitempty"`
	PromptTemplate string          `json:"prompt_template"`
	Enabled        bool            `json:"enabled"`
}

// WorkflowOutputField is a reference into the owner's verified local replies.
// Empty names produce an array. Named outputs form a flat string record.
type WorkflowOutputField struct {
	Branch int    `json:"branch"`
	Name   string `json:"name,omitempty"`
}

type WorkflowStep struct {
	TimeoutMS    WorkflowTimeoutMS     `json:"timeout_ms,omitempty"`
	OutputFields []WorkflowOutputField `json:"output_fields,omitempty"`
	ID           string                `json:"id"`
	Branch       int                   `json:"branch,omitempty"`
	ThreadID     string                `json:"thread_id,omitempty"`
	QueueNonce   string                `json:"queue_nonce,omitempty"`
	OutputJoin   []string              `json:"output_join,omitempty"`
	Name         string                `json:"name"`
	Prompt       string                `json:"message,omitempty"`
	NeedsReview  bool                  `json:"needs_review,omitempty"`
	Status       string                `json:"status"`
	StartedAt    *time.Time            `json:"started_at,omitempty"`
	FinishedAt   *time.Time            `json:"finished_at,omitempty"`
	Error        string                `json:"error,omitempty"`
}

type WorkflowApproval struct {
	StepID   string `json:"step_id"`
	ThreadID string `json:"thread_id,omitempty"`
	Title    string `json:"title"`
	Details  string `json:"details,omitempty"`
}

type SpaceWorkflowRun struct {
	Target          string            `json:"target_device_id,omitempty"`
	ID              string            `json:"id"`
	SpaceID         string            `json:"space_id"`
	ConversationID  string            `json:"channel_id"`
	WorkflowID      string            `json:"workflow_id"`
	WorkflowName    string            `json:"workflow_name"`
	Status          string            `json:"status"`
	ThreadID        string            `json:"thread_id,omitempty"`
	Steps           []WorkflowStep    `json:"steps"`
	PendingApproval *WorkflowApproval `json:"pending_approval,omitempty"`
	CreatedBy       string            `json:"created_by"`
	StartedAt       time.Time         `json:"started_at"`
	FinishedAt      *time.Time        `json:"finished_at,omitempty"`
}

type SpaceWorkflowRunInput struct {
	IdempotencyKey string         `json:"-"`
	Target         string         `json:"target_device_id,omitempty"`
	ConversationID string         `json:"channel_id"`
	WorkflowID     string         `json:"workflow_id"`
	WorkflowName   string         `json:"workflow_name"`
	Steps          []WorkflowStep `json:"steps"`
}

// NextScheduleTime computes the next UTC run time strictly after `from` for
// `every:N(s|m|h|d)`, `@hourly`, `@daily`, `@weekly`, or 5-field cron (`min hour dom month dow`).
func NextScheduleTime(expr string, from time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return time.Time{}, ErrScheduleInvalid
	}
	lower := strings.ToLower(trimmed)
	base := from.UTC().Truncate(time.Second)

	switch lower {
	case "@hourly":
		return base.Truncate(time.Hour).Add(time.Hour), nil
	case "@daily":
		y, m, d := base.Date()
		return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC), nil
	case "@weekly":
		y, m, d := base.Date()
		daysUntilSunday := (7 - int(base.Weekday())) % 7
		if daysUntilSunday == 0 {
			daysUntilSunday = 7
		}
		return time.Date(y, m, d+daysUntilSunday, 0, 0, 0, 0, time.UTC), nil
	}

	if strings.HasPrefix(lower, "every:") {
		spec := strings.TrimPrefix(lower, "every:")
		if len(spec) < 2 {
			return time.Time{}, ErrScheduleInvalid
		}
		unit := spec[len(spec)-1]
		n, err := strconv.Atoi(spec[:len(spec)-1])
		if err != nil || n <= 0 {
			return time.Time{}, ErrScheduleInvalid
		}
		var dur time.Duration
		switch unit {
		case 's':
			dur = time.Duration(n) * time.Second
		case 'm':
			dur = time.Duration(n) * time.Minute
		case 'h':
			dur = time.Duration(n) * time.Hour
		case 'd':
			dur = time.Duration(n) * 24 * time.Hour
		default:
			return time.Time{}, ErrScheduleInvalid
		}
		if dur < 10*time.Second {
			dur = 10 * time.Second
		}
		return base.Add(dur), nil
	}

	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return time.Time{}, ErrScheduleInvalid
	}
	mins, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return time.Time{}, err
	}
	hours, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return time.Time{}, err
	}
	doms, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return time.Time{}, err
	}
	months, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return time.Time{}, err
	}
	dows, err := parseCronField(fields[4], 0, 6)
	if err != nil {
		return time.Time{}, err
	}

	cand := base.Truncate(time.Minute).Add(time.Minute)
	limit := cand.Add(366 * 24 * time.Hour)
	for !cand.After(limit) {
		if !months[int(cand.Month())] {
			cand = time.Date(cand.Year(), cand.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !doms[cand.Day()] || !dows[int(cand.Weekday())] {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !hours[cand.Hour()] {
			cand = cand.Truncate(time.Hour).Add(time.Hour)
			continue
		}
		if !mins[cand.Minute()] {
			cand = cand.Add(time.Minute)
			continue
		}
		return cand, nil
	}
	return time.Time{}, ErrScheduleInvalid
}

func parseCronField(raw string, min, max int) (map[int]bool, error) {
	out := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, ErrScheduleInvalid
		}
		step := 1
		if base, stepStr, hasStep := strings.Cut(part, "/"); hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n <= 0 {
				return nil, ErrScheduleInvalid
			}
			step = n
			part = base
		}
		lo, hi := min, max
		if part != "*" {
			if a, b, hasRange := strings.Cut(part, "-"); hasRange {
				v1, err1 := strconv.Atoi(a)
				v2, err2 := strconv.Atoi(b)
				if err1 != nil || err2 != nil || v1 < min || v2 > max || v1 > v2 {
					return nil, ErrScheduleInvalid
				}
				lo, hi = v1, v2
			} else {
				v, err := strconv.Atoi(part)
				if err != nil {
					return nil, ErrScheduleInvalid
				}
				if min == 0 && max == 6 && v == 7 {
					v = 0
				}
				if v < min || v > max {
					return nil, ErrScheduleInvalid
				}
				lo, hi = v, v
			}
		}
		for v := lo; v <= hi; v += step {
			out[v] = true
		}
	}
	if len(out) == 0 {
		return nil, ErrScheduleInvalid
	}
	return out, nil
}

func VerifyWebhookSignature(secret string, body []byte, signatureHeader string) bool {
	if secret == "" {
		return false
	}
	sig := strings.TrimSpace(signatureHeader)
	sig = strings.TrimPrefix(sig, "sha256=")
	sigBytes, err := hex.DecodeString(sig)
	if err != nil || len(sigBytes) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(sigBytes, expected)
}

func WebhookMatchesFilters(eventTypes []string, branchFilter, eventType, branch string) bool {
	if len(eventTypes) > 0 {
		matched := false
		for _, allowed := range eventTypes {
			trimmed := strings.TrimSpace(allowed)
			if trimmed == "*" || strings.EqualFold(trimmed, eventType) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if filter := strings.TrimSpace(branchFilter); filter != "" && filter != "*" {
		if strings.HasSuffix(filter, "*") {
			prefix := strings.TrimSuffix(filter, "*")
			if !strings.HasPrefix(branch, prefix) {
				return false
			}
		} else if branch != filter {
			return false
		}
	}
	return true
}

func RenderWebhookPrompt(template, eventType string, payload []byte) string {
	bodyText := strings.TrimSpace(string(payload))
	if len(bodyText) > 8000 {
		bodyText = bodyText[:8000] + "\n...[truncated]"
	}
	out := strings.ReplaceAll(template, "{{event}}", eventType)
	out = strings.ReplaceAll(out, "{{payload}}", bodyText)
	if strings.TrimSpace(out) == "" {
		out = fmt.Sprintf("Webhook event %q received:\n\n%s", eventType, bodyText)
	}
	return out
}

func randomHexSecret(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
