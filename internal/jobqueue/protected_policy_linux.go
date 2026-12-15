// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
	"github.com/salman0ansari/noust-go/internal/release"
)

const policyOnlyProfile = "policy-only"

// Odd revisions are open, even revisions held; the last representable
// revision is open. Thus exhaustion cannot prevent lifting an existing hold.
const policyOnlyDDL = `CREATE TABLE protected_policy (
	id INTEGER PRIMARY KEY CHECK(id=1),
	revision INTEGER NOT NULL CHECK(revision>0),
	frozen INTEGER NOT NULL CHECK(frozen IN (0,1)),
	reason TEXT NOT NULL,
	CHECK((frozen=0 AND revision%2=1 AND reason='')
	   OR (frozen=1 AND revision%2=0 AND reason IN ('incident','maintenance')))
) STRICT`

type PolicyAction string
type PolicyReason string

const (
	PolicyHold        PolicyAction = "hold"
	PolicyLift        PolicyAction = "lift"
	PolicyIncident    PolicyReason = "incident"
	PolicyMaintenance PolicyReason = "maintenance"
)

var (
	ErrPolicyStale     = errors.New("protected policy revision is stale")
	ErrPolicyConflict  = errors.New("lift the existing hold before changing its reason")
	ErrPolicyExhausted = errors.New("protected policy revision limit reached")
)

// PolicyState is the current observation, not a job, credential or audit log.
type PolicyState struct {
	Revision int64
	Frozen   bool
	Reason   PolicyReason
}

// PolicyChange has no clock or expiry field. A hold is immediate and indefinite.
type PolicyChange struct {
	ExpectedRevision int64
	Action           PolicyAction
	Reason           PolicyReason
}

type PolicyResult struct {
	PolicyState
	Changed bool
}

func policyReasonValid(reason PolicyReason) bool {
	return reason == PolicyIncident || reason == PolicyMaintenance
}

func (s PolicyState) valid() bool {
	return s.Revision > 0 && ((!s.Frozen && s.Revision%2 == 1 && s.Reason == "") ||
		(s.Frozen && s.Revision%2 == 0 && policyReasonValid(s.Reason)))
}

func (c PolicyChange) valid() bool {
	return c.ExpectedRevision > 0 && ((c.Action == PolicyHold && policyReasonValid(c.Reason)) ||
		(c.Action == PolicyLift && c.Reason == ""))
}

func policyOnlyTransition(s PolicyState, c PolicyChange) (PolicyResult, error) {
	if !c.valid() {
		return PolicyResult{}, ErrInvalid
	}
	if !s.valid() {
		return PolicyResult{}, ErrLab
	}
	if s.Revision != c.ExpectedRevision {
		return PolicyResult{}, ErrPolicyStale
	}
	wantHold := c.Action == PolicyHold
	if s.Frozen == wantHold {
		if s.Reason != c.Reason {
			return PolicyResult{}, ErrPolicyConflict
		}
		return PolicyResult{PolicyState: s}, nil
	}
	if s.Revision == math.MaxInt64 {
		return PolicyResult{}, ErrPolicyExhausted
	}
	next := PolicyState{Revision: s.Revision + 1, Frozen: wantHold, Reason: c.Reason}
	if !next.valid() {
		return PolicyResult{}, ErrLab
	}
	return PolicyResult{PolicyState: next, Changed: true}, nil
}

type policyOnlyLedger struct {
	dir           *os.File
	root, binding string
	owner         Owner
	id            PairIdentity
	state         PolicyState
}

// ProtectedPolicyScope distinguishes this dormant profile from identity-only
// roots and from any future executable policy, even on the same app.
func ProtectedPolicyScope(owner Owner, domain string) string {
	text := fmt.Sprintf("noust/static-pair/v3/policy-only\x00%d\x00%d\x00%s",
		owner.ProjectID, owner.EnvironmentID, domain)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

func (l *policyOnlyLedger) peer() release.Pair {
	tag := sha256.Sum256([]byte("noust/job-pair/v3/policy-only\x00" + l.binding + "\x00" +
		l.id.Generation + "\x00" + l.id.Workspace + "\x00" + l.id.Domain))
	return release.Pair{Generation: l.id.Generation, Scope: ProtectedPolicyScope(l.owner, l.id.Domain),
		Workspace: l.id.Workspace, Ledger: fmt.Sprintf("%x", tag)}
}

func policyOnlyBinding(dir *os.File, owner Owner) string {
	tail, ok := strings.CutPrefix(protectedBinding(dir, owner), protectedFormat+" "+protectedProfile+" ")
	if !ok {
		return ""
	}
	return protectedFormat + " " + policyOnlyProfile + " " + tail
}

func (l *policyOnlyLedger) pinned() bool {
	if !private(l.root) || l.binding == "" || policyOnlyBinding(l.dir, l.owner) != l.binding {
		return false
	}
	parent, err := protectedpath.OpenParent(l.root)
	if err != nil {
		return false
	}
	defer parent.Close()
	again, err := os.OpenFile(protectedChild(parent, filepath.Base(l.root)), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer again.Close()
	opened, e1 := l.dir.Stat()
	named, e2 := again.Stat()
	if e1 != nil || e2 != nil || !os.SameFile(opened, named) {
		return false
	}
	names, err := again.Readdirnames(3)
	if err != nil || len(names) != 2 {
		return false
	}
	raw := make([]byte, len(l.binding))
	var h [100]byte
	return prefix(protectedChild(l.dir, pairedMarker), 0400, raw) && string(raw) == l.binding &&
		prefix(protectedChild(l.dir, dbName), 0600, h[:]) && string(h[:16]) == "SQLite format 3\x00" &&
		h[18] == 1 && h[19] == 1 && binary.BigEndian.Uint32(h[60:64]) == protectedVersion &&
		string(h[68:72]) == protectedFormat
}

func (l *policyOnlyLedger) dbPath() string { return protectedChild(l.dir, dbName) }

func openPolicyOnlyLedger(ctx context.Context, root string, owner Owner, domain string, create *PairIdentity) (*policyOnlyLedger, error) {
	if ctx == nil || owner.ProjectID <= 0 || owner.EnvironmentID <= 0 || !validDomain(domain) || !strings.HasSuffix(domain, ".test") {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parent, err := protectedpath.OpenParent(root)
	if err != nil {
		return nil, ErrLab
	}
	defer parent.Close()
	name := protectedChild(parent, filepath.Base(root))
	if create != nil && os.Mkdir(name, 0700) != nil {
		return nil, ErrLab
	}
	if !private(root) {
		return nil, ErrLab
	}
	dir, err := os.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ErrLab
	}
	ok := false
	defer func() {
		if !ok {
			_ = dir.Close()
		}
	}()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, ErrLocked
	}
	l := &policyOnlyLedger{dir: dir, root: root, owner: owner}
	if create != nil && newFile(l.dbPath(), 0600, "") != nil {
		return nil, ErrLab
	}
	l.binding = policyOnlyBinding(dir, owner)
	if create != nil {
		if l.binding == "" || initPolicyOnlyDB(ctx, l, *create) != nil ||
			newFile(protectedChild(dir, pairedMarker), 0400, l.binding) != nil || dir.Sync() != nil || parent.Sync() != nil {
			return nil, ErrLab
		}
	}
	if !l.pinned() || l.verifyReadOnly(ctx, domain) != nil || create != nil && l.id != *create || !l.pinned() {
		return nil, ErrLab
	}
	ok = true
	return l, nil
}

func initPolicyOnlyDB(ctx context.Context, l *policyOnlyLedger, p PairIdentity) error {
	db, err := protectedSQLite(l.dbPath(), "mode=rw&_busy_timeout=0&_synchronous=FULL&_txlock=immediate")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrLab
	}
	defer tx.Rollback()
	for _, stmt := range []string{fmt.Sprintf("PRAGMA application_id=%d", protectedApplication),
		fmt.Sprintf("PRAGMA user_version=%d", protectedVersion), identityDDL, pairDDL, policyOnlyDDL} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return ErrLab
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO lab_identity VALUES(1,?)", l.binding); err != nil {
		return ErrLab
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO paired_identity VALUES(1,?,?,?)", p.Generation, p.Workspace, p.Domain); err != nil {
		return ErrLab
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO protected_policy VALUES(1,1,0,'')"); err != nil || tx.Commit() != nil {
		return ErrLab
	}
	return nil
}

type policyRowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readPolicyOnlyRow(ctx context.Context, db policyRowReader) (PolicyState, error) {
	var s PolicyState
	if err := db.QueryRowContext(ctx, "SELECT revision,frozen,reason FROM protected_policy WHERE id=1").
		Scan(&s.Revision, &s.Frozen, &s.Reason); err != nil || !s.valid() {
		return PolicyState{}, ErrLab
	}
	return s, nil
}

func (l *policyOnlyLedger) verifyReadOnly(ctx context.Context, domain string) error {
	db, err := protectedSQLite(l.dbPath(), "mode=ro&immutable=1&_busy_timeout=0&_query_only=1")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return ErrLab
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return ErrLab
	}
	var queryOnly, trusted int
	var exact bool
	if conn.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly) != nil || queryOnly != 1 ||
		conn.QueryRowContext(ctx, "PRAGMA trusted_schema").Scan(&trusted) != nil || trusted != 0 ||
		conn.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM main.sqlite_schema)=3
		AND (SELECT count(*) FROM main.sqlite_schema WHERE sql IN (?,?,?))=3`,
			identityDDL, pairDDL, policyOnlyDDL).Scan(&exact) != nil || !exact {
		return ErrLab
	}
	var integrity, binding string
	if conn.QueryRowContext(ctx, "PRAGMA main.integrity_check(1)").Scan(&integrity) != nil || integrity != "ok" ||
		conn.QueryRowContext(ctx, "SELECT binding FROM lab_identity WHERE id=1").Scan(&binding) != nil || binding != l.binding ||
		conn.QueryRowContext(ctx, "SELECT generation,workspace,domain FROM paired_identity WHERE id=1").
			Scan(&l.id.Generation, &l.id.Workspace, &l.id.Domain) != nil || !l.id.valid() || l.id.Domain != domain {
		return ErrLab
	}
	l.state, err = readPolicyOnlyRow(ctx, conn)
	return err
}

// InitProtectedPolicyIdentity initializes metadata only; no policy operation
// is possible without the corresponding separately sealed workspace.
func InitProtectedPolicyIdentity(ctx context.Context, root string, owner Owner, p PairIdentity) (release.Pair, error) {
	if !p.valid() {
		return release.Pair{}, ErrInvalid
	}
	l, err := openPolicyOnlyLedger(ctx, root, owner, p.Domain, &p)
	if err != nil {
		return release.Pair{}, err
	}
	defer l.dir.Close()
	return l.peer(), nil
}

func policyPeersAreSiblings(root string, w release.PrivateWorkspace) bool {
	return root != w.Root && filepath.Dir(root) == filepath.Dir(w.Root)
}

func ProtectedPolicyStatus(ctx context.Context, root string, owner Owner, domain string, w release.PrivateWorkspace) (PolicyState, error) {
	if !policyPeersAreSiblings(root, w) {
		return PolicyState{}, ErrInvalid
	}
	l, err := openPolicyOnlyLedger(ctx, root, owner, domain, nil)
	if err != nil {
		return PolicyState{}, err
	}
	defer l.dir.Close()
	var state PolicyState
	err = w.WithProtectedPolicyPair(ctx, l.peer(), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !l.pinned() {
			return ErrLab
		}
		state = l.state
		return nil
	})
	if err != nil {
		return PolicyState{}, err
	}
	return state, nil
}

func ChangeProtectedPolicy(ctx context.Context, root string, owner Owner, domain string, w release.PrivateWorkspace, change PolicyChange) (PolicyResult, error) {
	return changeProtectedPolicy(ctx, root, owner, domain, w, change, nil)
}

// beforeCommit is a private per-call cancellation seam for synthetic tests.
// Normal calls have no observer, environment hook or execution surface.
func changeProtectedPolicy(ctx context.Context, root string, owner Owner, domain string, w release.PrivateWorkspace,
	change PolicyChange, beforeCommit func()) (PolicyResult, error) {
	if !change.valid() || !policyPeersAreSiblings(root, w) {
		return PolicyResult{}, ErrInvalid
	}
	l, err := openPolicyOnlyLedger(ctx, root, owner, domain, nil)
	if err != nil {
		return PolicyResult{}, err
	}
	defer l.dir.Close()
	var result PolicyResult
	err = w.WithProtectedPolicyPair(ctx, l.peer(), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !l.pinned() {
			return ErrLab
		}
		decision, err := policyOnlyTransition(l.state, change)
		if err != nil {
			return err
		}
		if !decision.Changed {
			result = decision
			return nil // stale/no-op/error never reaches mode=rw
		}
		result, err = l.commitPolicy(ctx, change, decision, beforeCommit)
		return err
	})
	if err != nil {
		return PolicyResult{}, err
	}
	return result, nil
}

func (l *policyOnlyLedger) commitPolicy(ctx context.Context, change PolicyChange, expected PolicyResult,
	beforeCommit func()) (PolicyResult, error) {
	if err := ctx.Err(); err != nil {
		return PolicyResult{}, err
	}
	if !l.pinned() {
		return PolicyResult{}, ErrLab
	}
	db, err := protectedSQLite(l.dbPath(), "mode=rw&_busy_timeout=0&_synchronous=FULL&_txlock=immediate")
	if err != nil {
		return PolicyResult{}, err
	}
	if err := l.writePolicy(ctx, db, change, expected, beforeCommit); err != nil {
		_ = db.Close()
		return PolicyResult{}, err
	}
	if db.Close() != nil || !l.pinned() {
		return PolicyResult{}, ErrStore
	}
	return expected, nil
}

func (l *policyOnlyLedger) writePolicy(ctx context.Context, db *sql.DB, change PolicyChange, expected PolicyResult,
	beforeCommit func()) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return safe(ctx, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA trusted_schema=OFF; PRAGMA temp_store=MEMORY"); err != nil {
		return safe(ctx, err)
	}
	var journal string
	var syncMode int
	if conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal) != nil || journal != "delete" ||
		conn.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode) != nil || syncMode != 2 {
		return ErrLab
	}
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return safe(ctx, err)
	}
	defer tx.Rollback()
	current, err := readPolicyOnlyRow(ctx, tx)
	if err != nil {
		return err
	}
	actual, err := policyOnlyTransition(current, change)
	if err != nil {
		return err
	}
	if current != l.state || actual != expected || !actual.Changed {
		return ErrLab
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	affected, err := tx.ExecContext(ctx, `UPDATE protected_policy SET revision=?,frozen=?,reason=?
		WHERE id=1 AND revision=? AND frozen=? AND reason=?`,
		actual.Revision, actual.Frozen, actual.Reason, current.Revision, current.Frozen, current.Reason)
	if err != nil {
		return safe(ctx, err)
	}
	if n, err := affected.RowsAffected(); err != nil || n != 1 {
		return ErrStore
	}
	if observed, err := readPolicyOnlyRow(ctx, tx); err != nil || observed != actual.PolicyState {
		return ErrStore
	}
	if beforeCommit != nil {
		beforeCommit()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A failed Commit is not evidence that nothing changed. Do not return a
	// fabricated state or retry. The caller must make a separate observation.
	if tx.Commit() != nil {
		return ErrStore
	}
	return nil
}
