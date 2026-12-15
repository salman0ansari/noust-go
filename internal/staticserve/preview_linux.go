// SPDX-License-Identifier: AGPL-3.0-or-later

// Package staticserve reads one explicitly approved index from a disposable
// private static workspace. It never listens, dials, publishes or runs HTML.
// Use a dedicated origin, never a route on an authenticated application.
package staticserve

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/salman0ansari/noust-go/internal/release"
)

var (
	ErrApproval = errors.New("expected a verified local selection and dedicated loopback endpoint")
	ErrRequest  = errors.New("not an authorized local index request")
)

// Approval is trusted, out-of-band operator input, not an instruction read
// from an HTTP request. Use the actual selected ID and independently reviewed
// tree and index SHA-256 values, never a forecast or an unchecked manifest.
type Approval struct {
	Workspace                    release.PrivateWorkspace `json:"-"`
	Current, SHA256, IndexSHA256 string                   `json:"-"`
}

func (Approval) String() string     { return "[private static approval]" }
func (a Approval) GoString() string { return a.String() }

// Preview is a capability for one endpoint and one selected release. Only
// the trusted operator holds it. Copies share revocation and read limits.
type Preview struct{ state *session }

type session struct {
	approval      Approval
	root          os.FileInfo
	endpoint      netip.AddrPort
	authorization string
	busy          sync.Mutex
	closed        atomic.Bool
}

func (Preview) String() string     { return "[private static preview]" }
func (p Preview) GoString() string { return p.String() }

func (a Approval) matches(proof release.Proof) bool {
	return proof.Current == a.Current && proof.SHA256 == a.SHA256 && proof.IndexSHA256 == a.IndexSHA256 &&
		proof.IndexBytes > 0 && proof.Bytes >= proof.IndexBytes
}

// New verifies an already selected private artifact. The endpoint must be
// the exact dedicated literal loopback address and nonprivileged port. A new
// random request credential is created even for a reopened identical selection.
func New(ctx context.Context, a Approval, endpoint netip.AddrPort) (*Preview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if endpoint.Port() < 1024 || (endpoint.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) && endpoint.Addr() != netip.IPv6Loopback()) ||
		a.Current == "" || len(a.SHA256) != 64 || len(a.IndexSHA256) != 64 {
		return nil, ErrApproval
	}
	proof, err := a.Workspace.Inspect(ctx)
	if err != nil || !a.matches(proof) {
		return nil, ErrApproval
	}
	root, err := os.Lstat(a.Workspace.Root)
	if err != nil || !root.IsDir() {
		return nil, ErrApproval
	}
	return newPreview(a, endpoint, root)
}

func newPreview(a Approval, endpoint netip.AddrPort, root os.FileInfo) (*Preview, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, ErrApproval
	}
	credential := "Bearer " + hex.EncodeToString(secret[:])
	clear(secret[:])
	return &Preview{state: &session{approval: a, root: root, endpoint: endpoint, authorization: credential}}, nil
}

// Close refuses subsequent authorization and requests. It does not retract
// bytes already being written or manage a listener.
func (p Preview) Close() error {
	if p.state != nil {
		p.state.closed.Store(true)
	}
	return nil
}

// Authorize supplies the session credential only to a canonical outbound
// request for this endpoint. The caller must use a direct, no-redirect
// transport and never log, forward or serialize an authorized request.
func (p Preview) Authorize(r *http.Request) error {
	s := p.state
	if s == nil || s.closed.Load() || !indexRequest(r) || r.RequestURI != "" || r.Response != nil || r.TLS != nil ||
		r.URL.Scheme != "http" || r.URL.Host != s.endpoint.String() || r.Host != r.URL.Host ||
		len(r.Header.Values("Authorization")) != 0 {
		return ErrRequest
	}
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	r.Header.Set("Authorization", s.authorization)
	return nil
}

// No decoding, cleaning, rewriting or file path extraction. The raw target
// is checked separately on the incoming request. Reject even empty queries.
func indexRequest(r *http.Request) bool {
	if r == nil || r.URL == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		(r.URL.Path != "/" && r.URL.Path != "/index.html") || r.URL.Opaque != "" || r.URL.OmitHost || r.URL.User != nil ||
		r.URL.RawPath != "" || r.URL.ForceQuery || r.URL.RawQuery != "" || r.URL.Fragment != "" || r.URL.RawFragment != "" ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 || (r.Body != nil && r.Body != http.NoBody) ||
		r.Context().Err() != nil {
		return false
	}
	// No cookies, browser-origin state, forwarding headers, ranges, method
	// overrides, upgrades or conditional requests. Always verify full bytes.
	for k, v := range r.Header {
		switch k {
		case "Accept", "Accept-Encoding", "User-Agent", "Authorization":
		case "Connection":
			if len(v) != 1 || v[0] != "close" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *session) accepts(r *http.Request) bool {
	if s.closed.Load() || !indexRequest(r) || r.TLS != nil || r.ProtoMajor != 1 || r.ProtoMinor != 1 ||
		r.RequestURI != r.URL.Path || r.URL.Host != "" || r.URL.Scheme != "" || r.Host != s.endpoint.String() {
		return false
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if !ok || local == nil || local.String() != s.endpoint.String() || err != nil || peer.Port() == 0 || peer.Addr() != s.endpoint.Addr() {
		return false
	}
	values := r.Header.Values("Authorization")
	return len(values) == 1 && subtle.ConstantTimeCompare([]byte(values[0]), []byte(s.authorization)) == 1
}

func (s *session) sameRoot() bool {
	fi, err := os.Lstat(s.approval.Workspace.Root)
	return err == nil && os.SameFile(s.root, fi)
}

func headers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
}

// ServeHTTP must be the entire private handler, not a path-cleaning mux.
// Responses are inert octet streams, not a browser application. A verified
// snapshot can finish writing while the owner switches to another release.
func (p Preview) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	headers(w)
	s := p.state
	if s == nil || !s.accepts(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// Bound full-tree scans and the in-memory verified response (at most
	// one 16 MiB index) including slow writes. No queue of waiting readers.
	if !s.busy.TryLock() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer s.busy.Unlock()
	if !s.sameRoot() {
		s.closed.Store(true)
		w.WriteHeader(http.StatusConflict)
		return
	}
	a := s.approval
	body, proof, err := a.Workspace.VerifiedIndex(r.Context(), a.Current)
	if err != nil || !a.matches(proof) || int64(len(body)) != proof.IndexBytes ||
		!s.sameRoot() || s.closed.Load() || r.Context().Err() != nil {
		// Fail closed on a changed selection or unverifiable root. An older
		// handler must not silently resume after observing a failed verification.
		if r.Context().Err() == nil {
			s.closed.Store(true)
		}
		w.WriteHeader(http.StatusConflict)
		return
	}
	writeIndex(w, r, proof, body)
}

func writeIndex(w http.ResponseWriter, r *http.Request, proof release.Proof, body []byte) {
	h := w.Header()
	digest, _ := hex.DecodeString(proof.IndexSHA256) // always produced by release verification
	h.Set("Content-Disposition", `attachment; filename="index.bin"`)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Repr-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	h.Set("X-Noust-Tree-SHA256", proof.SHA256)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
