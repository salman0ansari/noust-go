// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

const pairDDL = `CREATE TABLE paired_identity (
    id INTEGER PRIMARY KEY CHECK(id=1),
    generation TEXT NOT NULL CHECK(length(generation)=64),
    workspace TEXT NOT NULL CHECK(length(workspace)=64),
    domain TEXT NOT NULL CHECK(length(domain) BETWEEN 6 AND 253)
) STRICT`

const attemptDDL = `CREATE TABLE switch_attempt (
    id INTEGER PRIMARY KEY CHECK(id=1),
    body TEXT NOT NULL CHECK(length(body) BETWEEN 1 AND 2048),
    verdict TEXT NOT NULL CHECK(verdict IN ('running','completed','failed'))
) STRICT`

const stageDDL = `CREATE UNIQUE INDEX paired_stage ON static_jobs(release_id) WHERE kind!='rollback'`

var hex256 = regexp.MustCompile("^[a-f0-9]{64}$")

type PairIdentity struct {
	Generation, Workspace, Domain string
}

func (q *Queue) format() string {
	if q.managed {
		return "NJQ6"
	}
	if q.timed() {
		return "NJQ5"
	}
	if q.freeze {
		return "NJQ4"
	}
	if q.pair != nil {
		return "NJQ2"
	}
	return "NJQ1"
}
func (q *Queue) markerName() string {
	if q.pair != nil {
		return pairedMarker
	}
	return marker
}
func (q *Queue) formatVersion() uint32 {
	if q.managed {
		return 6
	}
	if q.timed() {
		return 5
	}
	if q.freeze {
		return 4
	}
	if q.pair != nil {
		return 2
	}
	return 1
}
func (q *Queue) applicationID() uint32 { return 1313493296 + q.formatVersion() }
func (q *Queue) schema() []string {
	ddl := []string{fmt.Sprintf("PRAGMA application_id=%d", q.applicationID()), fmt.Sprintf("PRAGMA user_version=%d", q.formatVersion()), identityDDL, jobsDDL, activeDDL}
	if q.pair != nil {
		ddl = append(ddl, pairDDL, attemptDDL, stageDDL)
	}
	if q.freeze {
		ddl = append(ddl, policyOnlyDDL, epochDDL)
	}
	if q.timed() {
		ddl = append(ddl, timedDDL)
	}
	return ddl
}
func (p PairIdentity) valid() bool {
	return hex256.MatchString(p.Generation) && hex256.MatchString(p.Workspace) && validDomain(p.Domain)
}

// Paired opens never run the generic orphan sweep. The coordinator must
// first acquire and validate the matching release workspace.
func InitPaired(ctx context.Context, root string, owner Owner, p PairIdentity) (*Queue, error) {
	if !p.valid() {
		return nil, ErrInvalid
	}
	return open(ctx, root, owner, (Limits{MaxConcurrentBuilds: 1, QueueLimit: 1}), true, &p)
}
func OpenPaired(ctx context.Context, root string, owner Owner, domain string) (*Queue, error) {
	if !validDomain(domain) {
		return nil, ErrInvalid
	}
	return open(ctx, root, owner, Limits{}, false, &PairIdentity{Domain: domain})
}
func (q *Queue) openPairIdentity(ctx context.Context) error {
	p, err := transact(ctx, q, func(tx *sql.Tx) (PairIdentity, error) {
		if err := q.verify(ctx, tx); err != nil {
			return PairIdentity{}, err
		}
		var p PairIdentity
		err := tx.QueryRowContext(ctx, "SELECT generation,workspace,domain FROM paired_identity WHERE id=1").
			Scan(&p.Generation, &p.Workspace, &p.Domain)
		if err != nil || !p.valid() || p.Domain != q.pair.Domain || q.pair.Generation != "" && p != *q.pair {
			return PairIdentity{}, ErrLab
		}
		var foreign bool
		if tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM static_jobs WHERE domain!=?)", p.Domain).Scan(&foreign) != nil || foreign {
			return PairIdentity{}, ErrLab
		}
		return p, nil
	})
	if err != nil {
		return err
	}
	*q.pair = p
	_, _, err = q.Attempt(ctx)
	return err
}

// Pair returns only consistency metadata for the trusted coordinator.
// The ledger digest commits to its verified root, database inode and pair.
func (q *Queue) Pair() (PairIdentity, string) {
	if q.pair == nil {
		return PairIdentity{}, ""
	}
	return *q.pair, q.pairTag(q.binding)
}
func (q *Queue) pairTag(label string) string {
	profile := "noust/job-pair/v2"
	if q.managed {
		profile = "noust/job-pair/v6/schedule-fixture"
	} else if q.timed() {
		profile = "noust/job-pair/v5"
	} else if q.freeze {
		profile = "noust/job-pair/v4"
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(profile+"\x00"+q.binding+"\x00"+
		q.pair.Generation+"\x00"+q.pair.Workspace+"\x00"+q.pair.Domain+"\x00"+label)))
}

type SwitchPins struct {
	Before, BeforeTree, BeforeIndex string
	TargetTree, TargetIndex         string
	TargetServed                    bool
}
type Attempt struct {
	Nonce             string
	Sequence, Started int64
	Request           Request
	Pins              SwitchPins
	Epoch             int64 `json:"epoch,omitempty"` // zero and absent for legacy v2
}
type PairedAttempt struct {
	Attempt
	Tag     string // correlation only, not an authorization grant
	Verdict Status
	Job     Job
}

func (a Attempt) valid() bool {
	p := a.Pins
	return hex256.MatchString(a.Nonce) && a.Sequence > 0 && a.Sequence <= MaxRecords && a.Started > 0 &&
		a.Request.valid() && p.Before != a.Request.ReleaseID &&
		hex256.MatchString(p.TargetTree) && hex256.MatchString(p.TargetIndex) &&
		((a.Request.Type == Deploy && p.Before == "" && p.BeforeTree == "" && p.BeforeIndex == "") ||
			(a.Request.Type != Deploy && releasePattern.MatchString(p.Before) &&
				len(p.Before) <= 255 && hex256.MatchString(p.BeforeTree) && hex256.MatchString(p.BeforeIndex))) &&
		(p.TargetServed == (a.Request.Type == Rollback))
}

func (q *Queue) readAttempt(ctx context.Context, tx *sql.Tx) (PairedAttempt, bool, error) {
	var raw string
	var a PairedAttempt
	err := tx.QueryRowContext(ctx, "SELECT body,verdict FROM switch_attempt WHERE id=1").Scan(&raw, &a.Verdict)
	if err == sql.ErrNoRows {
		var activating bool
		if tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM static_jobs WHERE activating=1)").Scan(&activating) != nil || activating {
			return PairedAttempt{}, false, ErrLab
		}
		return a, false, nil
	}
	if err != nil || q.managed || json.Unmarshal([]byte(raw), &a.Attempt) != nil || !a.Attempt.valid() ||
		a.Request.Domain != q.pair.Domain || !q.freeze && a.Epoch != 0 {
		return PairedAttempt{}, false, ErrLab
	}
	if q.freeze && (a.Request.Type == Rollback || q.checkEpoch(ctx, tx, a.Request.ID, a.Epoch) != nil) {
		return PairedAttempt{}, false, ErrLab
	}
	body, _ := json.Marshal(a.Attempt)
	if raw != string(body) {
		return PairedAttempt{}, false, ErrLab
	}
	var sequence int64
	if err := tx.QueryRowContext(ctx, "SELECT seq FROM static_jobs WHERE id=?", a.Request.ID).Scan(&sequence); err != nil || sequence != a.Sequence {
		return PairedAttempt{}, false, ErrLab
	}
	a.Job, err = q.get(ctx, tx, a.Request.ID)
	j := a.Job
	if err != nil || j.Request != a.Request || j.StartedAt == nil || j.StartedAt.UnixMicro() != a.Started ||
		j.Status != a.Verdict || (j.Status != Running && j.Status != Completed && j.Status != Failed) ||
		(j.Status == Running) != j.Activating || j.CancelRequested {
		return PairedAttempt{}, false, ErrLab
	}
	var otherActivating bool
	if tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM static_jobs WHERE activating=1 AND id!=?)",
		a.Request.ID).Scan(&otherActivating) != nil || otherActivating {
		return PairedAttempt{}, false, ErrLab
	}
	a.Tag = q.pairTag(raw)
	return a, true, nil
}
func (q *Queue) Attempt(ctx context.Context) (PairedAttempt, bool, error) {
	if q.pair == nil {
		return PairedAttempt{}, false, ErrTransition
	}
	type ans struct {
		a     PairedAttempt
		found bool
	}
	r, err := transact(ctx, q, func(tx *sql.Tx) (ans, error) {
		a, ok, err := q.readAttempt(ctx, tx)
		return ans{a, ok}, err
	})
	return r.a, r.found, err
}

func (q *Queue) BeginPaired(ctx context.Context, c Claim, expect Request, pins SwitchPins) (PairedAttempt, error) {
	if q.freeze {
		return PairedAttempt{}, ErrTransition
	}
	return q.beginPaired(ctx, c, expect, pins, 0)
}

func (q *Queue) beginPaired(ctx context.Context, c Claim, expect Request, pins SwitchPins, epoch int64) (PairedAttempt, error) {
	if q.managed || q.pair == nil || c.queue != q || c.id != expect.ID || expect.Domain != q.pair.Domain {
		return PairedAttempt{}, ErrTransition
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return PairedAttempt{}, ErrStore
	}
	return guardTransaction(ctx, q, func(tx *sql.Tx) (PairedAttempt, error) {
		if q.freeze {
			if err := q.checkEpoch(ctx, tx, c.id, epoch); err != nil {
				return PairedAttempt{}, err
			}
		}
		if _, ok, err := q.readAttempt(ctx, tx); ok || err != nil {
			return PairedAttempt{}, ErrTransition
		}
		j, err := q.get(ctx, tx, c.id)
		if err != nil || j.Request != expect || j.Status != Running || j.Activating || j.CancelRequested || j.StartedAt == nil {
			return PairedAttempt{}, ErrTransition
		}
		a := Attempt{Epoch: epoch, Nonce: hex.EncodeToString(nonce[:]), Started: j.StartedAt.UnixMicro(), Request: expect, Pins: pins}
		if err := tx.QueryRowContext(ctx, "SELECT seq FROM static_jobs WHERE id=?", c.id).Scan(&a.Sequence); err != nil || !a.valid() {
			return PairedAttempt{}, ErrTransition
		}
		// Check the latched request, never the caller's Claim.Job copy. This
		// runs only for a new reservation, not for recovery or settlement.
		if q.timed() {
			if _, err := q.checkTimed(ctx, tx, j.CreatedAt.UnixMicro(), &j); err != nil {
				return PairedAttempt{}, err
			}
		}
		raw, _ := json.Marshal(a)
		if _, err := tx.ExecContext(ctx, "INSERT INTO switch_attempt VALUES(1,?,'running')", string(raw)); err != nil {
			return PairedAttempt{}, err
		}
		if _, err := q.change(ctx, tx, c.id, Running, "activating=1"); err != nil {
			return PairedAttempt{}, err
		}
		staged, ok, err := q.readAttempt(ctx, tx)
		if err != nil || !ok {
			return PairedAttempt{}, ErrTransition
		}
		return staged, nil
	})
}

// SettlePaired is called only after the coordinator verifies the release
// evidence under its still-held lease. The old terminal outcome never changes.
func (q *Queue) SettlePaired(ctx context.Context, expected PairedAttempt, verdict Status, interrupted bool) (Job, error) {
	if q.pair == nil || verdict != Completed && verdict != Failed || verdict == Completed && interrupted {
		return Job{}, ErrTransition
	}
	return transact(ctx, q, func(tx *sql.Tx) (Job, error) {
		seen, ok, err := q.readAttempt(ctx, tx)
		if err != nil || !ok || seen.Tag != expected.Tag || seen.Attempt != expected.Attempt {
			return Job{}, ErrTransition
		}
		if seen.Verdict != Running {
			if seen.Verdict != verdict {
				return Job{}, ErrTransition
			}
			return seen.Job, nil
		}
		j, err := q.change(ctx, tx, seen.Request.ID, Running, "status=?,finished=max(?,started),cancelling=0,activating=0,interrupted=?", verdict, q.now().UnixMicro(), interrupted)
		if err != nil {
			return Job{}, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE switch_attempt SET verdict=? WHERE id=1", verdict); err != nil {
			return Job{}, err
		}
		return j, nil
	})
}
func (q *Queue) ClearPaired(ctx context.Context, expected PairedAttempt, verdict Status) error {
	if q.pair == nil || verdict != Completed && verdict != Failed {
		return ErrTransition
	}
	_, err := transact(ctx, q, func(tx *sql.Tx) (struct{}, error) {
		seen, ok, err := q.readAttempt(ctx, tx)
		if err != nil || !ok || seen.Tag != expected.Tag || seen.Attempt != expected.Attempt || seen.Verdict != verdict {
			return struct{}{}, ErrTransition
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM switch_attempt WHERE id=1")
		return struct{}{}, err
	})
	return err
}

func (q *Queue) PairedOrphans(ctx context.Context) error {
	if q.pair == nil {
		return ErrTransition
	}
	_, err := transact(ctx, q, func(tx *sql.Tx) (struct{}, error) {
		if _, ok, err := q.readAttempt(ctx, tx); err != nil || ok {
			return struct{}{}, ErrTransition
		}
		var bad bool
		if tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM static_jobs WHERE domain!=? OR activating=1)", q.pair.Domain).Scan(&bad) != nil || bad {
			return struct{}{}, ErrLab
		}
		if q.freeze {
			if err := q.verifyFreeze(ctx, tx); err != nil {
				return struct{}{}, err
			}
			// A committed hold/cancel wins even if its claimant died before
			// acknowledging it (and even if the hold has since been lifted).
			if _, err := tx.ExecContext(ctx, `UPDATE static_jobs SET status='cancelled',cancelling=0,
                finished=max(?,started) WHERE status='running' AND cancelling=1 AND activating=0`, q.now().UnixMicro()); err != nil {
				return struct{}{}, err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE static_jobs SET status='failed',interrupted=1,cancelling=0,activating=0,
			finished=max(?,coalesce(started,created)) WHERE status IN ('pending','running')`, q.now().UnixMicro())
		return struct{}{}, err
	})
	return err
}
