// Adapted from T3 Code guestAttachments.ts and GuestShareDecider.ts.
// 3230a8a3, MIT © 2026 T3 Tools Inc. See NOTICE.
package db

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Guest files are inert text inside an encrypted comment. They are never
// stored on disk as files, rendered as markup or retrieved via guest links.
type GuestCommentFile struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

var guestFileName = regexp.MustCompile(`(?i)^[a-z0-9_][a-z0-9 ._()-]*\.(txt|md|csv|json)$`)

// Mirror the desktop draft guard. Do not log or reflect rejected content.
var guestFileCredential = regexp.MustCompile(`(?i)(^|[^\w])(sk-(proj-)?|gh[pousr]_|github_pat_|glpat-|xox[baprs]-|AKIA|ASIA)[a-z0-9_-]{12,}|(^|[^\w])(bearer|basic)\s+[\w.+/=-]{8,}|(password|passwd|client[_-]?secret|api[_-]?key|auth[_-]?token|access[_-]?token|refresh[_-]?token|authorization|session[_-]?cookie)["']?\s*[:=]\s*\S+|-----BEGIN[\w\s]*PRIVATE\sKEY-----|[a-z][a-z0-9+.-]*://[^/\s@]+:[^/\s@]+@|eyJ[\w-]{6,}\.[\w-]{6,}\.[\w-]{12,}`)

func validGuestFiles(files []GuestCommentFile) bool {
	if len(files) == 0 || len(files) > 4 {
		return false
	}
	seen := map[string]bool{}
	total := 0
	for _, file := range files {
		total += len(file.Text)
		name := strings.ToLower(file.Name)
		if total > 16<<10 || len(file.Name) > 120 || utf8.RuneCountInString(file.Name) != len(file.Name) || !guestFileName.MatchString(file.Name) ||
			strings.Contains(name, "..") || seen[name] || strings.TrimSpace(file.Text) == "" ||
			!utf8.ValidString(file.Text) || strings.IndexFunc(file.Text, func(r rune) bool {
			return r == utf8.RuneError || unicode.In(r, unicode.Cf) ||
				(unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n')
		}) >= 0 || guestFileCredential.MatchString(file.Name+"\n"+file.Text) {
			return false
		}
		seen[name] = true
	}
	return true
}

// The legacy guest route returns message bodies, unlike the browser's
// allowlisted text projection. Strip member-only attachments there too.
func hideGuestFiles(msg *AgentThreadMessage) error {
	if msg.Kind != "comment" {
		return nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(msg.Body, &body); err != nil {
		return err
	}
	if _, ok := body["guest_files"]; !ok {
		return nil
	}
	delete(body, "guest_files")
	clean, err := json.Marshal(body)
	if err != nil {
		return err
	}
	msg.Body = clean
	return nil
}
