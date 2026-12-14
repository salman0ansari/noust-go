// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"fmt"
	"net/http"
	"strings"
)

const sessionsPath = "/api/auth/sessions"

const (
	browserSessionRequired = "This credential is not a browser session; there is no other session to leave signed in."
	noMatchingSession      = "No active session matches that prefix. It may have expired."
)

func revocationRoute(method, path string) (prefix string, others, handled bool) {
	if method == http.MethodPost && path == sessionsPath+"/revoke-others" {
		return "", true, true
	}
	if method != http.MethodDelete {
		return "", false, false
	}
	prefix, ok := strings.CutPrefix(path, sessionsPath+"/")
	if !ok || prefix == "" || strings.Contains(prefix, "/") ||
		prefix == "revoke-others" || prefix == "revoke-all" {
		return "", false, false
	}
	return prefix, false, true
}

func displayedPrefix(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func (g *gate) revokeSessions(w http.ResponseWriter, r *http.Request, principal session, prefix string, others bool) {
	if principal.sid == "master" {
		refuse(w, 400, "validation_error", browserSessionRequired)
		return
	}

	// Authentication can precede another request's sign-out. Recheck the
	// issued identity and CSRF under the same lock as the complete mutation.
	// A read already authenticated before sign-out can still finish.
	g.Lock()
	now := g.now()
	caller, ok := g.sessions[principal.key]
	if !ok || caller.key != principal.key || caller.sid != principal.sid ||
		caller.generation != principal.generation || caller.peer != principal.peer || !caller.alive(now) {
		g.Unlock()
		w.Header().Set("WWW-Authenticate", "Bearer")
		refuse(w, 401, "unauthorized", "Not authenticated")
		return
	}
	if !caller.validCSRF(r) {
		g.Unlock()
		refuse(w, 403, "forbidden", "Missing or invalid CSRF token")
		return
	}
	if !others && !displayedPrefix(prefix) {
		g.Unlock()
		refuse(w, 400, "validation_error", "Expected the 12 lowercase hexadecimal characters shown in the session list")
		return
	}
	if others {
		count := 0
		for key, e := range g.sessions {
			if key != caller.key && e.generation == caller.generation && e.alive(now) {
				delete(g.sessions, key)
				count++
			}
		}
		g.Unlock()
		writeJSON(w, 200, fields{"success": true, "message": fmt.Sprintf("Revoked %d other session(s)", count)})
		return
	}

	var target digest
	matches := 0
	for key, e := range g.sessions {
		if e.generation == caller.generation && e.alive(now) && strings.HasPrefix(e.sid, prefix) {
			target = key
			matches++
		}
	}
	switch {
	case matches == 0:
		g.Unlock()
		refuse(w, 404, "not_found", noMatchingSession)
	case matches != 1:
		g.Unlock()
		refuse(w, 400, "validation_error", "More than one active session matches that prefix")
	case target == caller.key:
		g.Unlock()
		refuseWithHint(w, 400, "validation_error", "That is the session you are using", "Use Sign out to end the current session.")
	default:
		delete(g.sessions, target)
		g.Unlock()
		writeJSON(w, 200, fields{"success": true, "revoked": prefix})
	}
}
