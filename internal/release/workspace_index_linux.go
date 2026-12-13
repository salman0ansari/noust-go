// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"time"
)

// Inspect verifies the current artifact, not just its checkpoint. An empty
// workspace has a zero proof. No mutable store or index escapes from Inspect.
func (w PrivateWorkspace) Inspect(ctx context.Context) (Proof, error) {
	s, err := w.open(ctx)
	if err != nil {
		return Proof{}, err
	}
	defer s.close()
	if s.Current == "" {
		return Proof{}, ctx.Err()
	}
	_, proof, err := s.readCurrent(ctx)
	return proof, err
}

// VerifiedIndex is for trusted local conformance callers, not a viewer
// endpoint. The returned bytes may contain arbitrary active HTML; never
// render or mount them on an authenticated origin.
func (w PrivateWorkspace) VerifiedIndex(ctx context.Context, expectedCurrent string) ([]byte, Proof, error) {
	s, err := w.open(ctx)
	if err != nil {
		return nil, Proof{}, err
	}
	defer s.close()
	if expectedCurrent == "" || s.Current != expectedCurrent {
		return nil, Proof{}, ErrSelection
	}
	return s.readCurrent(ctx)
}

func (s *store) readCurrent(ctx context.Context) ([]byte, Proof, error) {
	a, err := s.verify(ctx, s.Current)
	if err != nil {
		return nil, Proof{}, ErrWorkspace
	}
	return s.indexGET(ctx, s.Current, a)
}

// indexGET runs **inside** the release lock, immediately after full artifact
// verification. At activation this is before the successful-selection receipt
// is written. Exercise net/http's static response code in process: no client,
// transport, listener, DNS, user-controlled URL, path, or handler.
func (s *store) indexGET(ctx context.Context, id string, a artifact) ([]byte, Proof, error) {
	if id == "" || a.IndexBytes <= 0 || a.IndexBytes > maxFile || ctx.Err() != nil {
		return nil, Proof{}, ErrSelection
	}
	if selected, err := s.current(); err != nil || selected != id {
		return nil, Proof{}, ErrSelection
	}
	dir, err := openChild(s.releases, id, true, true)
	if err != nil {
		return nil, Proof{}, ErrSelection
	}
	defer dir.Close()
	f, err := openChild(dir, "index.html", false, true)
	if err != nil {
		return nil, Proof{}, ErrSelection
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || before.Size() != a.IndexBytes {
		return nil, Proof{}, ErrSelection
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1/", nil)
	response := httptest.NewRecorder()
	response.Header().Set("Content-Type", "application/octet-stream")
	response.Body.Grow(int(a.IndexBytes))
	http.ServeContent(response, req, "", time.Time{}, io.NewSectionReader(f, 0, a.IndexBytes))
	if response.Code != http.StatusOK || int64(response.Body.Len()) != a.IndexBytes {
		return nil, Proof{}, ErrSelection
	}
	// Close the gap between the scanner and opening index.html. A same-size
	// edit in that window would pass a length check and a before/after stat.
	// Verify the tree again while the response's inode is still pinned. The
	// bytes above exist only in memory and are discarded on any disagreement.
	if verified, err := s.verify(ctx, id); err != nil || verified != a {
		return nil, Proof{}, ErrSelection
	}
	after, err := os.Lstat(child(dir, "index.html"))
	if err != nil || !os.SameFile(before, after) || !safe(after, true) ||
		after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, Proof{}, ErrSelection
	}
	body := response.Body.Bytes()
	digest := sha256.Sum256(body)
	if selected, err := s.current(); err != nil || selected != id || ctx.Err() != nil {
		return nil, Proof{}, ErrSelection
	}
	return body, Proof{Current: id, SHA256: a.SHA256, IndexSHA256: hex.EncodeToString(digest[:]), Bytes: a.Bytes, IndexBytes: a.IndexBytes}, nil
}
