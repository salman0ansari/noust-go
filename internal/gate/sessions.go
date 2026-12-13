// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie  = "noust_go_session"
	csrfCookie     = "noust_go_csrf"
	csrfHeader     = "X-Noust-CSRF"
	lifetime       = 12 * time.Hour
	idle           = 30 * time.Minute
	lockout        = 15 * time.Minute
	maxSessions    = 64
	maxAttempts    = 5
	anonymousLimit = 120
	signedInLimit  = 1200
)

type session struct {
	key                    digest
	generation             digest
	csrf                   digest
	peer                   string
	sid                    string
	created, seen, expires time.Time
}

func (s session) alive(now time.Time) bool {
	return now.Before(s.expires) && now.Sub(s.seen) < idle
}

func (s session) validCSRF(r *http.Request) bool {
	fields := r.Header.Values(csrfHeader)
	if len(fields) != 1 {
		return false
	}
	check := sha256.Sum256([]byte(fields[0]))
	return subtle.ConstantTimeCompare(s.csrf[:], check[:]) == 1
}

type budget []time.Time

// Sliding one-minute windows, bounded by the number of live credentials plus
// one anonymous loopback budget. Rate headers are set on refusals as well.
func (b *budget) allow(h http.Header, limit int, now time.Time) bool {
	times := *b
	for len(times) > 0 && now.Sub(times[0]) >= time.Minute {
		times = times[1:]
	}
	ok := len(times) < limit
	if ok {
		times = append(times, now)
	}
	*b = times
	h.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(limit-len(times)))
	h.Set("X-RateLimit-Reset", strconv.FormatInt(times[len(times)-1].Add(time.Minute).Unix(), 10))
	if !ok {
		h.Set("Retry-After", seconds(times[0].Add(time.Minute).Sub(now)))
	}
	return ok
}

func seconds(d time.Duration) string { return strconv.Itoa(max(1, int(math.Ceil(d.Seconds())))) }

type entry struct {
	session
	budget budget
}

type registry struct {
	sync.Mutex
	sessions                  map[digest]*entry
	viewer, anon              budget
	failures                  int
	firstFailure, lockedUntil time.Time
}

var errFull = errors.New("session limit reached")

func (a *registry) issue(now time.Time, peer string, generation digest) (session, string, string, error) {
	for key, e := range a.sessions {
		if !e.alive(now) || e.generation != generation {
			delete(a.sessions, key)
		}
	}
	if len(a.sessions) >= maxSessions {
		return session{}, "", "", errFull
	}
	token, err := randomValue()
	if err != nil {
		return session{}, "", "", err
	}
	csrf, err := randomValue()
	if err != nil {
		return session{}, "", "", err
	}
	key := sha256.Sum256([]byte(token))
	s := session{
		key: key, generation: generation, csrf: sha256.Sum256([]byte(csrf)), peer: peer,
		sid: hex.EncodeToString(key[:16]), created: now, seen: now, expires: now.Add(lifetime),
	}
	a.sessions[key] = &entry{session: s}
	return s, token, csrf, nil
}

// Only the two loopback addresses can connect. They share the anonymous
// budget and lockout; valid credentials have their own budgets.
func (a *registry) failed(now time.Time) {
	if now.Sub(a.firstFailure) >= lockout {
		a.failures = 0
	}
	if a.failures == 0 {
		a.firstFailure = now
	}
	a.failures++
	if a.failures >= maxAttempts {
		a.lockedUntil = now.Add(lockout)
		a.failures = 0
	}
}

func (a *registry) locked(h http.Header, now time.Time) bool {
	if !now.Before(a.lockedUntil) {
		return false
	}
	h.Set("Retry-After", seconds(a.lockedUntil.Sub(now)))
	return true
}

// An explicit Authorization header always wins, including when invalid.
// No query-string credentials; cookie sessions must never work as master tokens.
func credential(r *http.Request) (value string, bearer, supplied bool) {
	if fields := r.Header.Values("Authorization"); len(fields) > 0 {
		scheme, token, ok := strings.Cut(fields[0], " ")
		if len(fields) != 1 || !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			return "", true, true
		}
		return token, true, true
	}
	cookies := r.CookiesNamed(sessionCookie)
	if len(cookies) == 1 {
		return cookies[0].Value, false, true
	}
	return "", false, len(cookies) != 0
}

func (a *registry) authenticate(w http.ResponseWriter, r *http.Request, peer string,
	generation digest, now time.Time) (session, bool) {
	value, bearer, supplied := credential(r)
	key := sha256.Sum256([]byte(value))
	a.Lock()
	if bearer && a.locked(w.Header(), now) {
		a.Unlock()
		refuse(w, 429, "locked_out", "Too many failed attempts")
		return session{}, false
	}
	var principal session
	b, limit := &a.anon, anonymousLimit
	if bearer && subtle.ConstantTimeCompare(key[:], generation[:]) == 1 {
		principal = session{sid: "master", generation: generation}
		b, limit = &a.viewer, signedInLimit
	} else if record, ok := a.sessions[key]; ok && record.peer == peer {
		if !record.alive(now) || record.generation != generation {
			delete(a.sessions, key)
			supplied = false // expired or rotated is not a credential guess
		} else {
			record.seen = now
			principal = record.session
			b, limit = &record.budget, signedInLimit
		}
	}
	if !b.allow(w.Header(), limit, now) {
		a.Unlock()
		refuse(w, 429, "rate_limited", "Too many requests")
		return session{}, false
	}
	if principal.sid == "" && supplied {
		if a.locked(w.Header(), now) {
			a.Unlock()
			refuse(w, 429, "locked_out", "Too many failed attempts")
			return session{}, false
		}
		a.failed(now)
	}
	a.Unlock()
	return principal, true
}

// Only sessions attached to this viewer credential; never Python's user list.
func (g *gate) listSessions(w http.ResponseWriter, principal session, now time.Time) {
	g.Lock()
	sessions := make([]session, 0, len(g.sessions))
	for _, e := range g.sessions {
		if e.alive(now) && e.generation == principal.generation {
			sessions = append(sessions, e.session)
		}
	}
	g.Unlock()
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].seen.After(sessions[j].seen) })
	result := make([]fields, 0, len(sessions))
	for _, s := range sessions {
		result = append(result, fields{
			"sid_prefix": s.sid[:12], "client_ip": s.peer, "created_at": s.created.Unix(),
			"last_seen": s.seen.Unix(), "expires_at": s.expires.Unix(), "is_current": s.sid == principal.sid,
			"kind": "master", "account_id": nil,
		})
	}
	var current any
	if principal.sid != "master" {
		current = principal.sid
	}
	writeJSON(w, 200, fields{"active_sessions": len(result), "current_session": current, "sessions": result})
}
