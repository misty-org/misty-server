package email

import (
	"html"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func messageFor(row db.OutgoingEmail) (Message, bool) {
	m := Message{To: row.Recipient, CustomID: "misty-" + row.ID}
	switch row.Kind {
	case db.EmailSetup, db.EmailSignIn:
		if row.Link == "" || row.SetupKey == "" {
			return m, false
		}
		m.Subject, m.Text, m.HTML = keyEmail(row.Kind == db.EmailSignIn, row.Link, setupServer(row.Link), row.SetupKey)
	case db.EmailClosed, db.EmailDeletionWarning:
		if row.DeleteAt == nil {
			return m, false
		}
		m.Subject, m.Text, m.HTML = closingEmail(row.Kind == db.EmailDeletionWarning, *row.DeleteAt, row.Link)
	case db.EmailInvitation:
		if row.Link == "" {
			return m, false
		}
		m.Subject, m.Text, m.HTML = invitationEmail(row.InviterName, row.SpaceName, row.Link)
	case db.EmailConfirm:
		if row.Link == "" {
			return m, false
		}
		m.Subject, m.Text, m.HTML = confirmEmail(row.Link)
	case db.EmailPasswordReset:
		if row.Link == "" {
			return m, false
		}
		m.Subject, m.Text, m.HTML = passwordResetEmail(row.Link)
	case db.EmailPasswordResetGoogle:
		m.Subject, m.Text, m.HTML = passwordResetGoogleEmail()
	case db.EmailNewSignIn, db.EmailSessionRevoked:
		if row.Link == "" {
			return m, false
		}
		m.Subject, m.Text, m.HTML = securityEmail(row.Kind == db.EmailSessionRevoked, row.Detail, row.Link)
	case db.EmailNewReports:
		if row.Detail.OpenReports < 1 {
			return m, false
		}
		m.Subject, m.Text, m.HTML = newReportsEmail(row.Detail)
	default:
		return m, false
	}
	return m, true
}

func setupServer(link string) string {
	parsed, err := url.Parse(link)
	if err != nil {
		return ""
	}
	fragment, _ := url.ParseQuery(parsed.Fragment)
	return fragment.Get("server")
}

func keyEmail(signIn bool, link, server, key string) (subject, text, htmlBody string) {
	subject, opening, button := "Your Misty account is ready", "Your Misty account is ready.", "Set up Misty"
	closing := "The key works once and expires in 7 days. After it signs you in, Misty asks you to choose a password."
	if signIn {
		subject, opening, button = "Sign in to Misty", "Here is your sign-in link.", "Sign in to Misty"
		closing = "The key works once and expires in 7 days. It also lets you set a new password. If you didn't ask for it, ignore this email; your password stays the same."
	}
	open := "Open this link on the device where Misty is installed:"
	typed := "Or, in Misty's setup, enter this key"
	if server != "" {
		typed += " with the server " + server
	}
	typed += ":"
	text = strings.Join([]string{opening, open, link, typed, key, closing}, "\n\n") + "\n"
	htmlBody = htmlStart + paragraph(opening) + paragraph(open) +
		`<p style="margin:0 0 16px"><a href="` + html.EscapeString(link) + `" style="display:inline-block;padding:10px 16px;background:#111;color:#fff;text-decoration:none;border-radius:6px">` + button + `</a></p>` +
		`<p style="margin:0 0 16px;word-break:break-all;color:#555">` + html.EscapeString(link) + `</p>` +
		paragraph(typed) + monospace(key) + paragraph(closing) + htmlEnd
	return subject, text, htmlBody
}

func closingEmail(warning bool, deleteAt time.Time, keepURL string) (subject, text, htmlBody string) {
	date := deleteAt.UTC().Format("January 2, 2006 at 15:04 UTC")
	subject = "Your Misty account is read-only"
	opening := "Your Misty account has been closed, so it is now read-only."
	if warning {
		subject = "Your Misty account will be deleted on " + deleteAt.UTC().Format("January 2")
		opening = "Your Misty account is still read-only, and it will be deleted in 3 days."
	}
	keep := "To keep your account as it is, contact whoever runs your server before then."
	if keepURL != "" {
		keep = "To keep your account as it is, go here before then: " + keepURL
	}
	paragraphs := []string{
		opening,
		"You can still sign in and export everything until " + date + ". To export, choose Export on the notice in the Misty app; your files are also in the Library.",
		keep,
		"After " + date + ", your account and everything in it are deleted for good.",
	}
	text = strings.Join(paragraphs, "\n\n") + "\n"
	var body strings.Builder
	body.WriteString(htmlStart)
	for _, p := range paragraphs {
		if keepURL != "" && p == keep {
			body.WriteString(`<p style="margin:0 0 16px">` + html.EscapeString(strings.TrimSuffix(p, keepURL)) + `<a href="` + html.EscapeString(keepURL) + `" style="color:#111">` + html.EscapeString(keepURL) + `</a></p>`)
			continue
		}
		body.WriteString(paragraph(p))
	}
	body.WriteString(htmlEnd)
	return subject, text, body.String()
}

func invitationEmail(inviter, space, link string) (subject, text, htmlBody string) {
	if inviter == "" {
		inviter = "Someone"
	}
	if space == "" {
		space = "a Space"
	}
	subject = inviter + " invited you to " + space + " on Misty"
	opening := inviter + " invited you to " + space + " on Misty."
	open := "With Misty installed, open this link to accept. If your mail app won't open it, copy it into your web browser's address bar:"
	closing := "If you weren't expecting this, you can ignore it."
	text = strings.Join([]string{opening, open, link, closing}, "\n\n") + "\n"
	htmlBody = htmlStart + paragraph(opening) + paragraph(open) + monospace(link) + paragraph(closing) + htmlEnd
	return subject, text, htmlBody
}

func confirmEmail(link string) (subject, text, htmlBody string) {
	subject = "Confirm your email for Misty"
	opening := "Confirm your email to finish creating your Misty account."
	closing := "The link expires in 24 hours. If you didn't create this account, ignore this email and don't open the link."
	text = strings.Join([]string{opening, link, closing}, "\n\n") + "\n"
	htmlBody = htmlStart + paragraph(opening) +
		`<p style="margin:0 0 16px"><a href="` + html.EscapeString(link) + `" style="display:inline-block;padding:10px 16px;background:#111;color:#fff;text-decoration:none;border-radius:6px">Confirm email</a></p>` +
		`<p style="margin:0 0 16px;word-break:break-all;color:#555">` + html.EscapeString(link) + `</p>` +
		paragraph(closing) + htmlEnd
	return subject, text, htmlBody
}

func passwordResetEmail(link string) (subject, text, htmlBody string) {
	subject = "Reset your Misty password"
	opening := "Someone asked to reset the password of your Misty account. To choose a new one, open this link:"
	closing := "The link works once and expires in 30 minutes. A new password signs you out everywhere. If you didn't ask for this, ignore this email; your password stays the same."
	text = strings.Join([]string{opening, link, closing}, "\n\n") + "\n"
	htmlBody = htmlStart + paragraph(opening) +
		`<p style="margin:0 0 16px"><a href="` + html.EscapeString(link) + `" style="display:inline-block;padding:10px 16px;background:#111;color:#fff;text-decoration:none;border-radius:6px">Choose a new password</a></p>` +
		`<p style="margin:0 0 16px;word-break:break-all;color:#555">` + html.EscapeString(link) + `</p>` +
		paragraph(closing) + htmlEnd
	return subject, text, htmlBody
}

func passwordResetGoogleEmail() (subject, text, htmlBody string) {
	subject = "Sign in to Misty with Google"
	opening := "Someone asked to reset the password of your Misty account. It has no password, because you sign in with Google."
	advice := "To sign in, choose Continue with Google in Misty."
	closing := "If you didn't ask for this, ignore this email; nothing has changed."
	text = strings.Join([]string{opening, advice, closing}, "\n\n") + "\n"
	return subject, text, htmlStart + paragraph(opening) + paragraph(advice) + paragraph(closing) + htmlEnd
}

var platformNames = map[string]string{"macos": "Mac", "windows": "Windows", "linux": "Linux", "ios": "iPhone or iPad",
	"android": "Android", "web": "web browser"}

func securityEmail(revoked bool, detail db.EmailDetail, link string) (subject, text, htmlBody string) {
	device := strings.TrimSpace(detail.Name)
	if device == "" {
		device = "a device"
	}
	if platform := platformNames[detail.Platform]; platform != "" {
		device += " (" + platform + ")"
	}
	when := ""
	if at, err := time.Parse(time.RFC3339, detail.At); err == nil {
		when = " on " + at.UTC().Format("January 2, 2006 at 15:04 UTC")
	}
	subject = "New sign-in to your Misty account"
	opening := "Your Misty account was signed in on " + device + when + "."
	advice := "If this was you, there is nothing to do. If it wasn't, change your password and sign that device out in Misty's Settings, under Sessions:"
	if revoked {
		subject = "A Misty session was signed out"
		opening = "Misty signed out your session on " + device + when + " because its sign-in was used twice, which can mean it was copied."
		advice = "Sign in again on that device. If you didn't expect this, change your password and check your sessions in Misty's Settings:"
	}
	text = strings.Join([]string{opening, advice, link}, "\n\n") + "\n"
	htmlBody = htmlStart + paragraph(opening) + paragraph(advice) + monospace(link) + htmlEnd
	return subject, text, htmlBody
}

const (
	htmlStart = `<!doctype html><html><body style="margin:0;padding:24px;background:#fff;color:#111;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;font-size:15px;line-height:1.5"><div style="max-width:520px">`
	htmlEnd   = `<p style="margin:24px 0 0;color:#777;font-size:13px">Misty</p></div></body></html>`
)

func paragraph(text string) string {
	return `<p style="margin:0 0 16px">` + html.EscapeString(text) + `</p>`
}

func monospace(text string) string {
	return `<p style="margin:0 0 16px;font-family:ui-monospace,Menlo,monospace;font-size:15px;word-break:break-all">` + html.EscapeString(text) + `</p>`
}
