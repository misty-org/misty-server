package app

import (
	"fmt"
	"strings"
)

// A role is the part of the work that one copy of the server does. On one computer a single copy does all of it. On several,
// each part has copies of its own, so a busy one never slows down the others.
type role string

const (
	roleAll        role = "all"
	roleRequests   role = "requests"
	roleLive       role = "live"
	roleBackground role = "background"
)

func serverRole() (role, error) {
	switch chosen := role(strings.ToLower(setting("MISTY_ROLE"))); chosen {
	case "":
		return roleAll, nil
	case roleAll, roleRequests, roleLive, roleBackground:
		return chosen, nil
	default:
		return "", fmt.Errorf("MISTY_ROLE must be all, requests, live or background, not %q", chosen)
	}
}

// live holds for a copy that keeps connections open: live updates, page editing and calls.
func (r role) live() bool { return r == roleAll || r == roleLive }

func (r role) background() bool { return r == roleAll || r == roleBackground }
