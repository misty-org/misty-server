package api

import (
	"net/http"
	"path"
	"strings"
)

// A device that signed in but was not confirmed yet may be used for what people do together: a Space's chats, tasks and
// Library. Everything that reaches the person's computers and agents, holds a secret, changes how the account is
// protected, or decides who is in a Space waits until another device confirms this one. What isn't listed here stays
// closed, so a new route is closed until someone adds it.

type unconfirmedAccess int

const (
	unconfirmedRead unconfirmedAccess = iota + 1
	unconfirmedWrite
)

// unconfirmedRoutes are the routes outside a Space. A name in braces stands for any one part, and an ending /* for the
// route and everything under it.
var unconfirmedRoutes = map[string]unconfirmedAccess{
	// What signs the device out, keeps it signed in, or gets it confirmed.
	"/logout":                          unconfirmedWrite,
	"/auth/refresh":                    unconfirmedWrite,
	"/me/device-confirmations/current": unconfirmedWrite,
	"/me/recovery/*":                   unconfirmedWrite,

	"/server/capabilities":           unconfirmedRead,
	"/me":                            unconfirmedRead,
	"/me/avatar/*":                   unconfirmedWrite,
	"/me/banner":                     unconfirmedWrite,
	"/me/status":                     unconfirmedWrite,
	"/me/emoji-favorites":            unconfirmedWrite,
	"/me/notification-prefs":         unconfirmedWrite,
	"/me/reminders/*":                unconfirmedWrite,
	"/me/saved-messages/*":           unconfirmedWrite,
	"/me/scheduled-messages/*":       unconfirmedWrite,
	"/me/person-notes/{user}":        unconfirmedWrite,
	"/me/space-people":               unconfirmedRead,
	"/me/unread-channels":            unconfirmedRead,
	"/people/{user}/avatar":          unconfirmedRead,
	"/blocks/*":                      unconfirmedWrite,
	"/statuses":                      unconfirmedRead,
	"/search":                        unconfirmedRead,
	"/gifs/*":                        unconfirmedRead,
	"/calls/config":                  unconfirmedRead,
	"/calls/{room}/token":            unconfirmedWrite,
	"/invite-links/{code}":           unconfirmedWrite,
	"/space-invitations/{token}":     unconfirmedWrite,
	"/realtime":                      unconfirmedRead,
	"/realtime/tickets":              unconfirmedWrite,
	"/rooms/tickets":                 unconfirmedWrite,
	"/spaces":                        unconfirmedWrite,
	"/spaces/invitations/{invite}/*": unconfirmedWrite,
}

// unconfirmedSpaceRoutes are the routes of one Space, without /spaces/{space} in front.
var unconfirmedSpaceRoutes = map[string]unconfirmedAccess{
	"/":                   unconfirmedRead,
	"/avatar":             unconfirmedRead,
	"/members/*":          unconfirmedRead,
	"/roles":              unconfirmedRead,
	"/channel-links":      unconfirmedRead,
	"/emoji/*":            unconfirmedRead,
	"/stickers/*":         unconfirmedRead,
	"/welcome":            unconfirmedRead,
	"/onboarding":         unconfirmedRead,
	"/analytics":          unconfirmedRead,
	"/shared-media":       unconfirmedRead,
	"/pins":               unconfirmedRead,
	"/teams/*":            unconfirmedRead,
	"/team-setups":        unconfirmedRead,
	"/team-cycles/*":      unconfirmedRead,
	"/me/*":               unconfirmedWrite,
	"/messages/*":         unconfirmedWrite,
	"/conversations/*":    unconfirmedWrite,
	"/threads":            unconfirmedWrite,
	"/read":               unconfirmedWrite,
	"/read-all":           unconfirmedWrite,
	"/sidebar-prefs":      unconfirmedWrite,
	"/polls/*":            unconfirmedWrite,
	"/events/*":           unconfirmedWrite,
	"/comments/*":         unconfirmedWrite,
	"/tasks/*":            unconfirmedWrite,
	"/task-comments/*":    unconfirmedWrite,
	"/task-favorites":     unconfirmedWrite,
	"/task-inbox/*":       unconfirmedWrite,
	"/task-labels/*":      unconfirmedWrite,
	"/task-resources/*":   unconfirmedWrite,
	"/task-subscriptions": unconfirmedRead,
	"/task-views/*":       unconfirmedWrite,
	"/projects/*":         unconfirmedWrite,
	"/project-updates/*":  unconfirmedWrite,
	"/artifacts/*":        unconfirmedWrite,
	"/library/*":          unconfirmedWrite,
	"/attachments/*":      unconfirmedWrite,
}

// unconfirmedSpaceExceptions stay closed inside what is open above. They hand work to a Bot, hold a workflow that runs
// on people's computers, change or remove many things at once, or decide who may see a channel.
var unconfirmedSpaceExceptions = []string{
	"/messages/{message}/bot-mentions",
	"/messages/bulk-delete",
	"/projects/{project}/workflows/*",
	"/tasks/import/*",
	"/conversations/{conversation}/overwrites",
}

func routeMatches(pattern, route string) bool {
	open := false
	if rest, ok := strings.CutSuffix(pattern, "/*"); ok {
		pattern, open = rest, true
	}
	want, have := strings.Split(pattern, "/"), strings.Split(route, "/")
	if len(have) < len(want) || (len(have) > len(want) && !open) {
		return false
	}
	for i, part := range want {
		if !strings.HasPrefix(part, "{") && part != have[i] {
			return false
		}
	}
	return true
}

func routeAccess(routes map[string]unconfirmedAccess, route string) unconfirmedAccess {
	most := unconfirmedAccess(0)
	for pattern, access := range routes {
		if access > most && routeMatches(pattern, route) {
			most = access
		}
	}
	return most
}

// plainRoute gives the route a request is about, or nothing when its path could be read in two ways: with a step up, an
// empty part, or a slash hidden in a part.
func plainRoute(r *http.Request) string {
	if strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") || path.Clean(r.URL.Path) != r.URL.Path {
		return ""
	}
	return normalizeRoutePath(r.URL.Path)
}

// AllowedUnconfirmed holds for what a device may do before it is confirmed.
func AllowedUnconfirmed(r *http.Request) bool {
	route := plainRoute(r)
	if route == "" {
		return false
	}
	access := routeAccess(unconfirmedRoutes, route)
	if rest, ok := strings.CutPrefix(route, "/spaces/"); ok && access == 0 {
		_, inside, _ := strings.Cut(rest, "/")
		inside = "/" + inside
		for _, closed := range unconfirmedSpaceExceptions {
			if routeMatches(closed, inside) {
				return false
			}
		}
		access = routeAccess(unconfirmedSpaceRoutes, inside)
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return access >= unconfirmedRead
	}
	return access == unconfirmedWrite
}
