// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/salman0ansari/noust-go/internal/control"
)

// PrivateWorkspace is an operator-only adapter for one disposable static
// fixture. The paths and account decision come from the trusted local caller,
// never a manifest, web request or backup. It holds no open files or cache:
// every call reopens the marked root and takes the CLI's exclusive lock.
type PrivateWorkspace struct{ Root string }

type Source struct{ Dir, Commit string }

// Pin binds a reviewed byte snapshot to one source, root and inventory.
// It detects mix-ups; it is neither an access grant nor a publisher signature.
type Pin struct {
	ExpectedCurrent string `json:"expected_current"`
	SHA256          string `json:"sha256"`
	IndexSHA256     string `json:"index_sha256"`
	Seal            string `json:"seal"`
}

// Proof describes the selected, verified artifact. It contains no paths or
// content. Previous and Changed describe only the operation just completed.
type Proof struct {
	Current     string `json:"current"`
	Previous    string `json:"previous,omitempty"`
	SHA256      string `json:"sha256"`
	IndexSHA256 string `json:"index_sha256"`
	Bytes       int64  `json:"bytes"`
	IndexBytes  int64  `json:"index_bytes"`
	Changed     bool   `json:"changed"`
}

// Never propagate raw filesystem errors or attacker-chosen entry names.
var (
	ErrWorkspace = errors.New("private static workspace unavailable, busy or inconsistent")
	ErrPin       = errors.New("invalid, changed or stale static source; review a new plan")
	ErrSelection = errors.New("invalid, stale or unconfirmed static selection")
	ErrSwitch    = errors.New("static switch failed; inspect the workspace before retrying")
)

// Recovery reports the durable outcome of the private switch transaction.
// It includes no paths, pins or content. "none" means no published intent
// was left to reconcile.
type Recovery struct {
	Outcome string `json:"recovery"`
	Current string `json:"current"`
}

// Recover reconciles only a provable interrupted selection. It never falls
// back to a different release or changes an inconsistent workspace.
func (w PrivateWorkspace) Recover(ctx context.Context) (Recovery, error) {
	if err := w.check(ctx); err != nil {
		return Recovery{}, err
	}
	s, err := openStoreHandles(w.Root)
	if err != nil {
		return Recovery{}, ErrWorkspace
	}
	defer s.close()
	if err := s.load(true); err != nil {
		return Recovery{}, ErrWorkspace
	}
	report, err := s.recoverSwitch(ctx)
	if err != nil {
		return Recovery{}, errJournal
	}
	return report, nil
}

func (w PrivateWorkspace) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || !validPath(w.Root) {
		return ErrWorkspace
	}
	return nil
}

// Init only creates a new root. Never adopt an existing directory.
func (w PrivateWorkspace) Init(ctx context.Context) error {
	if err := w.check(ctx); err != nil {
		return err
	}
	if err := initRoot(w.Root); err != nil {
		return ErrWorkspace
	}
	return nil
}

func (w PrivateWorkspace) open(ctx context.Context) (*store, error) {
	if err := w.check(ctx); err != nil {
		return nil, err
	}
	s, err := openStore(w.Root)
	if err != nil {
		return nil, ErrWorkspace
	}
	return s, nil
}

func (w PrivateWorkspace) accepts(src Source) bool {
	return validPath(src.Dir) && !overlap(w.Root, src.Dir) &&
		(src.Commit == "" || commitRE.MatchString(src.Commit))
}

func (s *store) planSeal(w PrivateWorkspace, src Source, pin Pin) string {
	mac := hmac.New(sha256.New, s.key)
	// Paths cannot contain NUL. Other fields are validated identifiers or
	// fixed-width hashes. Include even the never-active releases: staging
	// another candidate must invalidate an outstanding publish decision.
	fmt.Fprintf(mac, "static-plan-v1\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00",
		w.Root, src.Dir, src.Commit, pin.ExpectedCurrent, pin.SHA256, pin.IndexSHA256)
	for _, r := range s.Releases {
		fmt.Fprintf(mac, "%s:%s:%t\n", r.ID, r.SHA256, r.Served)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// Plan computes content pins without publishing or selecting a release.
func (w PrivateWorkspace) Plan(ctx context.Context, src Source) (Pin, error) {
	s, err := w.open(ctx)
	if err != nil {
		return Pin{}, err
	}
	defer s.close()
	return s.planWorkspace(ctx, w, src)
}

func (s *store) planWorkspace(ctx context.Context, w PrivateWorkspace, src Source) (Pin, error) {
	if !w.accepts(src) {
		return Pin{}, ErrPin
	}
	plan, err := s.prepare(ctx, request{op: "plan", source: src.Dir, commit: src.Commit})
	if err != nil {
		return Pin{}, ErrPin
	}
	dir, err := walk(src.Dir, false)
	if err != nil {
		return Pin{}, ErrPin
	}
	defer dir.Close()
	f, err := openChild(dir, "index.html", false, false)
	if err != nil {
		return Pin{}, ErrPin
	}
	defer f.Close()
	hash := sha256.New()
	if n, err := io.Copy(hash, io.LimitReader(f, plan.IndexBytes+1)); err != nil || n != plan.IndexBytes {
		return Pin{}, ErrPin
	}
	if err := ctx.Err(); err != nil {
		return Pin{}, err
	}
	pin := Pin{ExpectedCurrent: s.Current, SHA256: plan.SHA256, IndexSHA256: hex.EncodeToString(hash.Sum(nil))}
	pin.Seal = s.planSeal(w, src, pin)
	return pin, nil
}

// Publish stages exactly the reviewed tree, verifies the private copy, then
// promotes it under the same lease. A failed gate can leave an unserved stage;
// it must never become a rollback target.
func (w PrivateWorkspace) Publish(ctx context.Context, src Source, pin Pin) (Proof, error) {
	s, err := w.open(ctx)
	if err != nil {
		return Proof{}, err
	}
	defer s.close()
	if !w.accepts(src) || pin.ExpectedCurrent != s.Current || !digestRE.MatchString(pin.SHA256) ||
		!digestRE.MatchString(pin.IndexSHA256) || !digestRE.MatchString(pin.Seal) ||
		!hmac.Equal([]byte(pin.Seal), []byte(s.planSeal(w, src, pin))) {
		return Proof{}, ErrPin
	}
	if s.Current != "" {
		if _, err := s.verify(ctx, s.Current); err != nil {
			return Proof{}, ErrWorkspace
		}
	}
	staged, err := s.prepare(ctx, request{op: "stage", source: src.Dir, commit: src.Commit, digest: pin.SHA256})
	if err != nil {
		return Proof{}, ErrPin
	}
	// Do not unlock to re-open or trust plan's forecast ID. Import only
	// the new checkpoint, verified against this root and the expected pin.
	r, err := s.inspect(staged.ID)
	if err != nil || r.Served || r.SHA256 != pin.SHA256 {
		return Proof{}, ErrWorkspace
	}
	s.Releases = append([]record{r}, s.Releases...)
	return s.selectStatic(ctx, request{op: "activate", id: r.ID}, pin.IndexSHA256)
}

// Rollback requires explicit, distinct IDs and an older successful receipt.
// Never infer a target from a partial history or treat a staged build as
// a served release. Static fixtures have no database or migration history.
func (w PrivateWorkspace) Rollback(ctx context.Context, expectedCurrent, target string) (Proof, error) {
	s, err := w.open(ctx)
	if err != nil {
		return Proof{}, err
	}
	defer s.close()
	if expectedCurrent == "" || s.Current != expectedCurrent || !validID(target) {
		return Proof{}, ErrSelection
	}
	inv := control.Inventory{Current: control.ReleaseID(s.Current), Present: make(map[control.ReleaseID]control.ReleaseStatus, len(s.Releases))}
	for _, r := range s.Releases {
		status := control.Built
		if r.ID == s.Current {
			status = control.Active
		} else if r.Served {
			status = control.Superseded
		}
		inv.Present[control.ReleaseID(r.ID)] = status
	}
	plan, err := control.Decide(inv, control.Request{Target: control.ReleaseID(target)})
	if err != nil || plan.Operation != control.Rollback {
		return Proof{}, ErrSelection
	}
	return s.selectStatic(ctx, request{op: "rollback", id: string(plan.Target)}, "")
}

func (s *store) selectStatic(ctx context.Context, q request, expectedIndex string) (Proof, error) {
	var proof Proof
	switched, err := s.switchRelease(ctx, q, func(ctx context.Context, id string, a artifact) error {
		_, candidate, err := s.indexGET(ctx, id, a)
		if err != nil || (expectedIndex != "" && candidate.IndexSHA256 != expectedIndex) {
			return ErrSelection
		}
		proof = candidate
		return nil
	})
	if err != nil || !switched.Changed || proof.Current != switched.Current {
		return Proof{}, ErrSwitch
	}
	proof.Previous, proof.Changed = switched.Previous, true
	return proof, nil
}
