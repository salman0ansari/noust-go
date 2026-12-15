// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"syscall"
)

// Pair names a newly initialized synthetic ledger/workspace, never an
// existing release root. All identities are private consistency digests.
type Pair struct {
	Generation, Scope, Workspace, Ledger string
}

func (s *store) pairDigest(p Pair, role string) (string, error) {
	if !s.paired || !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) {
		return "", ErrWorkspace
	}
	fi, err := s.root.Stat()
	if err != nil || !safe(fi, true) {
		return "", ErrWorkspace
	}
	st := fi.Sys().(*syscall.Stat_t)
	m := hmac.New(sha256.New, s.key)
	profile := "noust/release-pair/v2"
	if s.protected != nil {
		_, profile = s.protected.profile.namespaces()
	}
	fmt.Fprintf(m, "%s\x00%s\x00%d:%d:%d\x00%s\x00%s", profile, role, st.Uid, st.Dev, st.Ino, p.Generation, p.Scope)
	if role == "binding" {
		if !digestRE.MatchString(p.Workspace) || !digestRE.MatchString(p.Ledger) {
			return "", ErrWorkspace
		}
		fmt.Fprintf(m, "\x00%s\x00%s", p.Workspace, p.Ledger)
	}
	return hex.EncodeToString(m.Sum(nil)), nil
}

type pairRecord struct {
	Pair
	Seal string
}

func (w PrivateWorkspace) SeedPair(ctx context.Context, p Pair) (string, error) {
	if err := w.check(ctx); err != nil {
		return "", err
	}
	if !digestRE.MatchString(p.Generation) || !digestRE.MatchString(p.Scope) ||
		p.Workspace != "" || p.Ledger != "" {
		return "", ErrWorkspace
	}
	if err := initRootKind(w.Root, pairedRootMarker); err != nil {
		return "", ErrWorkspace
	}
	s, err := openStoreHandlesKind(w.Root, true)
	if err != nil {
		return "", ErrWorkspace
	}
	defer s.close()
	return s.pairDigest(p, "workspace")
}

func (s *store) pairRecord(p Pair) (string, error) {
	root, err := s.pairDigest(p, "workspace")
	if err != nil || root != p.Workspace {
		return "", ErrWorkspace
	}
	seal, err := s.pairDigest(p, "binding")
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(pairRecord{p, seal})
	if err != nil || len(raw) > switchLimit {
		return "", ErrWorkspace
	}
	return string(raw), nil
}

func (w PrivateWorkspace) SealPair(ctx context.Context, p Pair) error {
	if err := w.check(ctx); err != nil {
		return err
	}
	s, err := openStoreHandlesKind(w.Root, true)
	if err != nil {
		return ErrWorkspace
	}
	defer s.close()
	if err := s.load(false); err != nil || len(s.Releases) != 0 || s.Current != "" {
		return ErrWorkspace
	}
	raw, err := s.pairRecord(p)
	if err != nil || put(s.root, pairingName, raw) != nil || s.root.Sync() != nil {
		return ErrWorkspace
	}
	return nil
}

// PairLease is always acquired after the dedicated queue lease. It never
// leaves the in-process coordinator or gains authority over another root.
type PairLease struct {
	w             PrivateWorkspace
	s             *store
	reconcileOnly bool // NRP5 recovery can settle, never stage or switch.
}

func (w PrivateWorkspace) OpenPair(ctx context.Context, p Pair, pending bool) (*PairLease, error) {
	if err := w.check(ctx); err != nil {
		return nil, err
	}
	s, err := openStoreHandlesKind(w.Root, true)
	if err != nil {
		return nil, ErrWorkspace
	}
	expected, err := s.pairRecord(p)
	got, exists, readErr := s.switchFile(pairingName)
	if err != nil || readErr != nil || !exists || !hmac.Equal([]byte(expected), []byte(got)) || s.load(pending) != nil {
		s.close()
		return nil, ErrWorkspace
	}
	return &PairLease{w: w, s: s}, nil
}
func (l *PairLease) Close() { l.s.close() }

func (l *PairLease) Plan(ctx context.Context, src Source) (Pin, error) {
	if l.reconcileOnly || l.s.load(false) != nil {
		return Pin{}, ErrWorkspace
	}
	return l.s.planWorkspace(ctx, l.w, src)
}
func (l *PairLease) StageReviewed(ctx context.Context, src Source, pin Pin) (StageReceipt, error) {
	if l.reconcileOnly || l.s.load(false) != nil {
		return StageReceipt{}, ErrWorkspace
	}
	return l.s.stageWorkspace(ctx, l.w, src, pin)
}
func (l *PairLease) VerifyStage(ctx context.Context, r StageReceipt) error {
	if l.reconcileOnly || l.s.load(false) != nil {
		return ErrWorkspace
	}
	return l.s.checkQueuedStage(ctx, l.w, r)
}
func (l *PairLease) Inspect(ctx context.Context) (Proof, error) {
	if err := l.s.load(false); err != nil {
		return Proof{}, ErrWorkspace
	}
	if l.s.Current == "" {
		return Proof{}, ctx.Err()
	}
	_, p, err := l.s.readCurrent(ctx)
	return p, err
}
func (l *PairLease) VerifiedIndex(ctx context.Context, expected string) ([]byte, Proof, error) {
	if err := l.s.load(false); err != nil {
		return nil, Proof{}, ErrWorkspace
	}
	if expected == "" || expected != l.s.Current {
		return nil, Proof{}, ErrSelection
	}
	return l.s.readCurrent(ctx)
}

// PairSwitch carries reviewed content and a durable attempt correlation. It
// never describes a source path, health URL, command or permission.
type PairSwitch struct {
	Binding, Before, BeforeTree, BeforeIndex, Target, TargetTree, TargetIndex string
	TargetServed                                                              bool
}

func (p PairSwitch) valid(bound bool) bool {
	return ((!bound && p.Binding == "") || (bound && digestRE.MatchString(p.Binding))) &&
		((p.Before == "" && p.BeforeTree == "" && p.BeforeIndex == "") || ValidCheckPins(p.Before, p.BeforeTree, p.BeforeIndex)) &&
		ValidCheckPins(p.Target, p.TargetTree, p.TargetIndex) && p.Before != p.Target
}

func (s *store) stageBytesMatch(ctx context.Context, id, tree, index string) bool {
	a, err := s.verify(ctx, id)
	if err != nil || a.SHA256 != tree {
		return false
	}
	dir, err := openChild(s.releases, id, true, true)
	if err != nil {
		return false
	}
	defer dir.Close()
	f, err := openChild(dir, "index.html", false, true)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, a.IndexBytes+1))
	return err == nil && n == a.IndexBytes && hex.EncodeToString(h.Sum(nil)) == index && ctx.Err() == nil
}

func (s *store) pairArtifacts(ctx context.Context, p PairSwitch) bool {
	if p.Before != "" {
		old := s.lookup(p.Before)
		if !old.Served || !s.stageBytesMatch(ctx, p.Before, p.BeforeTree, p.BeforeIndex) {
			return false
		}
	}
	return s.stageBytesMatch(ctx, p.Target, p.TargetTree, p.TargetIndex)
}

// CheckSwitch runs before the activating barrier, while holding the same
// lease that will perform the switch. Unreviewed/no-op selections fail.
func (l *PairLease) CheckSwitch(ctx context.Context, p PairSwitch) error {
	s := l.s
	if l.reconcileOnly || s.protected != nil && p.TargetServed || !p.valid(false) || s.load(false) != nil || !s.selectionIs(p.Before) ||
		s.lookup(p.Target).Served != p.TargetServed || !s.pairArtifacts(ctx, p) ||
		p.TargetServed && (p.Before == "" || !older(p.Target, p.Before)) {
		return ErrSelection
	}
	return nil
}

func (l *PairLease) Switch(ctx context.Context, p PairSwitch, observe func(string)) (Proof, error) {
	if !p.valid(true) {
		return Proof{}, ErrSelection
	}
	preflight := p
	preflight.Binding = ""
	if err := l.CheckSwitch(ctx, preflight); err != nil {
		return Proof{}, err
	}
	s := l.s
	s.observeSwitch = observe
	defer func() { s.observeSwitch = nil }()
	op := "activate"
	if p.TargetServed {
		op = "rollback"
	}
	var proof Proof
	r, err := s.switchReleaseBound(ctx, request{op: op, id: p.Target}, func(ctx context.Context, id string, a artifact) error {
		_, got, err := s.indexGET(ctx, id, a)
		if err != nil || got.SHA256 != p.TargetTree || got.IndexSHA256 != p.TargetIndex {
			return ErrSelection
		}
		proof = got
		return nil
	}, p.Binding)
	if err != nil || !r.Changed || proof.Current != p.Target {
		return Proof{}, ErrSwitch
	}
	proof.Previous = p.Before
	proof.Changed = true
	return proof, nil
}

func (p PairSwitch) matches(j switchFrame) bool {
	return j.Binding == p.Binding && j.Before == p.Before && j.BeforeHash == p.BeforeTree &&
		j.Target == p.Target && j.TargetHash == p.TargetTree && j.TargetServed == p.TargetServed
}

func (l *PairLease) Clean(ctx context.Context) error {
	if l.s.load(false) != nil {
		return ErrSwitch
	}
	_, err := l.Inspect(ctx)
	return err
}

// A durable terminal row is only allowed to acknowledge finalized
// filesystem state. It cannot repair a newly inconsistent pointer or receipt.
func (s *store) noPairScratch() bool {
	for _, name := range []string{switchDraftName, switchReceiptName} {
		if _, exists, err := s.switchFile(name); err != nil || exists {
			return false
		}
	}
	for _, name := range []string{switchLinkName, switchFallbackName} {
		if id, err := s.switchLink(name); err != nil || id != "" {
			return false
		}
	}
	return true
}

func (s *store) pairedProof(ctx context.Context, p PairSwitch) (Proof, error) {
	if err := s.load(true); err != nil || !s.lookup(p.Target).Served {
		return Proof{}, ErrSwitch
	}
	_, proof, err := s.readCurrent(ctx)
	if err != nil || proof.Current != p.Target || proof.SHA256 != p.TargetTree || proof.IndexSHA256 != p.TargetIndex {
		return Proof{}, ErrSwitch
	}
	proof.Previous, proof.Changed = p.Before, true
	return proof, nil
}

// Reconcile returns a verified decision without consuming the paired frame.
// A terminal expectation is checked before recovery mutates either store.
func (l *PairLease) Reconcile(ctx context.Context, p PairSwitch, terminal string) (outcome string, proof Proof, err error) {
	s := l.s
	if s.protected != nil && p.TargetServed || !p.valid(true) || (terminal != "" && terminal != "completed" && terminal != "failed") ||
		s.load(true) != nil || !s.pairArtifacts(ctx, p) {
		return "", Proof{}, ErrSwitch
	}
	raw, frame, err := s.switchFile(switchJournalName)
	if err != nil {
		return "", Proof{}, ErrSwitch
	}
	draft := false
	if !frame {
		raw, draft, err = s.switchFile(switchDraftName)
		if err != nil {
			return "", Proof{}, ErrSwitch
		}
	}
	decision := "failed"
	if frame || draft {
		j, err := s.decodeFrame(raw)
		if err != nil || !p.matches(j) || draft && j.Phase != switchPrepared {
			return "", Proof{}, ErrSwitch
		}
		if j.Phase == switchAccepted {
			decision = "completed"
		}
	} else if terminal == "completed" {
		decision = "completed" // only after an exact terminal SQLite outcome
	}
	if terminal != "" {
		expected, served := p.Before, p.TargetServed
		if terminal == "completed" {
			expected, served = p.Target, true
		}
		if decision != terminal || !s.noPairScratch() || !s.selectionIs(expected) || s.lookup(p.Target).Served != served {
			return "", Proof{}, ErrSwitch
		}
		if terminal == "failed" {
			return terminal, Proof{}, ctx.Err()
		}
		proof, err := s.pairedProof(ctx, p)
		if err != nil {
			return "", Proof{}, err
		}
		return terminal, proof, nil
	}
	if !frame && !draft {
		if !s.selectionIs(p.Before) || s.lookup(p.Target).Served != p.TargetServed {
			return "", Proof{}, ErrSwitch
		}
	}
	got, err := s.recoverSwitchWithBinding(ctx, p.Binding)
	if err != nil {
		return "", Proof{}, ErrSwitch
	}
	if decision == "failed" {
		if got.Current != p.Before || got.Outcome == "completed" {
			return "", Proof{}, ErrSwitch
		}
		return decision, Proof{}, nil
	}
	if got.Current != p.Target || (frame && got.Outcome != "completed") {
		return "", Proof{}, ErrSwitch
	}
	proof, err = s.pairedProof(ctx, p)
	if err != nil {
		return "", Proof{}, err
	}
	return decision, proof, nil
}

// Ack is called after seeing the durable, exact terminal ledger record under
// both leases. A missing frame can represent a completed preceding cleanup.
func (l *PairLease) Ack(ctx context.Context, p PairSwitch, terminal string) error {
	if terminal != "completed" && terminal != "failed" {
		return ErrSwitch
	}
	if decision, _, err := l.Reconcile(ctx, p, terminal); err != nil || decision != terminal {
		return ErrSwitch
	}
	s := l.s
	_, exists, err := s.switchFile(switchJournalName)
	if err != nil {
		return ErrSwitch
	}
	if exists {
		if s.finishSwitch() != nil {
			return ErrSwitch
		}
	} else if s.root.Sync() != nil {
		return ErrSwitch
	}
	return nil
}
