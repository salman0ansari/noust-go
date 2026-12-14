// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
)

// StageReceipt identifies an actual unserved stage, never a forecast. It is
// an in-process consistency check for a trusted private lab only. Keep the
// receipt with the caller, not in the queue, logs or a serialized request.
// No access decision is represented by this value.
type StageReceipt struct {
	ID, ExpectedCurrent, SHA256, IndexSHA256, Seal string `json:"-"`
}

func (StageReceipt) String() string   { return "[private stage receipt]" }
func (StageReceipt) GoString() string { return "[private stage receipt]" }

func (s *store) stageReceiptSeal(w PrivateWorkspace, r StageReceipt) string {
	// Use a separate purpose from source plans, stage records and successful
	// selection receipts. Every component is validated and NUL-free.
	mac := hmac.New(sha256.New, s.key)
	fmt.Fprintf(mac, "queue-stage-v1\x00%s\x00%s\x00%s\x00%s\x00%s\x00", w.Root, r.ID, r.ExpectedCurrent, r.SHA256, r.IndexSHA256)
	for _, entry := range s.Releases {
		fmt.Fprintf(mac, "%s:%s:%t\n", entry.ID, entry.SHA256, entry.Served)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// StageReviewed consumes a valid review without changing the selection.
// Enqueue only after receiving a verified ID. A failed attempt may leave an
// unserved artifact, but never a receipt that would authorize a retry.
func (w PrivateWorkspace) StageReviewed(ctx context.Context, src Source, pin Pin) (StageReceipt, error) {
	s, err := w.open(ctx)
	if err != nil {
		return StageReceipt{}, err
	}
	defer s.close()
	return s.stageWorkspace(ctx, w, src, pin)
}

func (s *store) stageWorkspace(ctx context.Context, w PrivateWorkspace, src Source, pin Pin) (StageReceipt, error) {
	if !w.accepts(src) || pin.ExpectedCurrent != s.Current || !digestRE.MatchString(pin.SHA256) ||
		!digestRE.MatchString(pin.IndexSHA256) || !digestRE.MatchString(pin.Seal) ||
		!hmac.Equal([]byte(pin.Seal), []byte(s.planSeal(w, src, pin))) {
		return StageReceipt{}, ErrPin
	}
	if s.Current != "" {
		if _, err := s.verify(ctx, s.Current); err != nil {
			return StageReceipt{}, ErrWorkspace
		}
	}
	staged, err := s.prepare(ctx, request{op: "stage", source: src.Dir, commit: src.Commit, digest: pin.SHA256})
	if err != nil || !staged.Changed || !validID(staged.ID) {
		return StageReceipt{}, ErrPin
	}
	rec, err := s.inspect(staged.ID)
	if err != nil || rec.Served || rec.SHA256 != pin.SHA256 {
		return StageReceipt{}, ErrWorkspace
	}
	// nextID refuses a clock regression or an out-of-sequence ID. load()
	// will therefore reconstruct this exact inventory on a fresh open.
	s.Releases = append([]record{rec}, s.Releases...)
	r := StageReceipt{ID: rec.ID, ExpectedCurrent: s.Current, SHA256: pin.SHA256, IndexSHA256: pin.IndexSHA256}
	r.Seal = s.stageReceiptSeal(w, r)
	if err := s.checkQueuedStage(ctx, w, r); err != nil {
		return StageReceipt{}, err
	}
	return r, nil
}

// VerifyStage checks a pending stage before admission. The lock is not held
// by the caller. ActivateReviewed repeats the check inside its own lease.
func (w PrivateWorkspace) VerifyStage(ctx context.Context, r StageReceipt) error {
	s, err := w.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	return s.checkQueuedStage(ctx, w, r)
}

func (s *store) checkQueuedStage(ctx context.Context, w PrivateWorkspace, r StageReceipt) error {
	if !validID(r.ID) || r.ExpectedCurrent != s.Current || !digestRE.MatchString(r.SHA256) ||
		!digestRE.MatchString(r.IndexSHA256) || !digestRE.MatchString(r.Seal) ||
		!hmac.Equal([]byte(r.Seal), []byte(s.stageReceiptSeal(w, r))) {
		return ErrSelection
	}
	record := s.lookup(r.ID)
	if record.ID == "" || record.Served || record.SHA256 != r.SHA256 {
		return ErrSelection
	}
	if s.Current != "" {
		if _, err := s.verify(ctx, s.Current); err != nil {
			return ErrWorkspace
		}
	}
	// Receipt verification must not serve or select the new artifact, even
	// briefly. Check its own private tree and fixed index directly.
	a, err := s.verify(ctx, r.ID)
	if err != nil || a.SHA256 != r.SHA256 {
		return ErrSelection
	}
	dir, err := openChild(s.releases, r.ID, true, true)
	if err != nil {
		return ErrSelection
	}
	defer dir.Close()
	index, err := openChild(dir, "index.html", false, true)
	if err != nil {
		return ErrSelection
	}
	defer index.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(index, a.IndexBytes+1))
	if err != nil || n != a.IndexBytes || hex.EncodeToString(hash.Sum(nil)) != r.IndexSHA256 {
		return ErrSelection
	}
	if current, err := s.current(); err != nil || current != s.Current {
		return ErrSelection
	}
	return ctx.Err()
}

// ActivateReviewed verifies the original receipt after the queue's activation
// barrier. No current source files are consulted; only the private copy can be
// selected. A stale receipt must not be replaced with an implicit new plan.
func (w PrivateWorkspace) ActivateReviewed(ctx context.Context, r StageReceipt) (Proof, error) {
	s, err := w.open(ctx)
	if err != nil {
		return Proof{}, err
	}
	defer s.close()
	if err := s.checkQueuedStage(ctx, w, r); err != nil {
		return Proof{}, err
	}
	return s.selectStatic(ctx, request{op: "activate", id: r.ID}, r.IndexSHA256)
}
