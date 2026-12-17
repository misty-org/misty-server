package api

import (
	_ "embed"
	"html/template"
	"mime"
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

//go:generate cp ../../../../misty-ui/src/patterns/GuestThreadBrowser.gohtml guest_browser.gohtml
//go:embed guest_browser.gohtml
var guestHTML string

var guestPage = template.Must(template.New("guest").Parse(guestHTML))

func GuestBrowserPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	nonce, err := security.GenerateSecureToken()
	if err != nil {
		http.Error(w, "Unable to open this page.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	_ = guestPage.Execute(w, map[string]string{"Nonce": nonce})
}

// All authority comes from the invitation or its short-lived session.
// Never use a signed-in account, ambient cookie, URL or referrer.
func GuestBrowserSession(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "guest_origin"})
			return
		}
		if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"code": "guest_format"})
			return
		}
		var req db.GuestBrowserRequest
		if decodeJSONUpTo(w, r, &req, 64<<10) != nil {
			return
		}
		result, err := database.GuestBrowser(r.Context(), req)
		if err != nil {
			writeGuestLinkError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
