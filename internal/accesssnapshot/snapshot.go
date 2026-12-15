// SPDX-License-Identifier: AGPL-3.0-or-later

// Package accesssnapshot checks role policy facts for a pinned, synthetic
// SQLite fixture. It is not an authenticator or a live request authorizer.
package accesssnapshot

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"

	"github.com/salman0ansari/noust-go/internal/accessgo"
)

// Filename is the only file read beneath the explicitly supplied root.
const Filename = "access-fixture.db"

// Kind names the requested resource, not its effective grant scope.
type Kind string

const (
	Project     Kind = "project"
	Application Kind = "application"
	Service     Kind = "service"
)

// Request carries expectations, not authorities. Each nonzero relationship
// is checked against the fixture before a policy is returned. A project never
// silently stands in for a missing app, environment or service.
type Request struct {
	Root                             string
	SHA256                           [sha256.Size]byte
	AccountID                        int64
	Kind                             Kind
	TeamID, ProjectID, EnvironmentID int64
	AppID                            int64
	Domain                           string
	ServiceID                        int64
	ServiceName                      string
}

// Synthetic DNS labels only, no URLs, wildcard or case normalization.
var fixtureDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)

func (r Request) valid() bool {
	if r.AccountID <= 0 || r.TeamID <= 0 || r.ProjectID <= 0 || r.SHA256 == [sha256.Size]byte{} {
		return false
	}
	noService := r.ServiceID == 0 && r.ServiceName == ""
	if r.Kind == Project {
		return noService && r.AppID == 0 && r.Domain == "" && r.EnvironmentID == 0
	}
	if r.AppID <= 0 || r.EnvironmentID < 0 || len(r.Domain) > 253 || !fixtureDomain.MatchString(r.Domain) {
		return false
	}
	if r.Kind == Application {
		return noService
	}
	return r.Kind == Service && r.ServiceID > 0 && r.ServiceName != "" && len(r.ServiceName) <= 255
}

// Snapshot is bound to one exact request including the input digest.
// Only the zero value is safe to reuse across fixture generations: it denies.
type Snapshot struct {
	request   Request
	placement accessgo.Scope
	policy    accessgo.Policy
}

// Can reports a permission bit at the checked placement. It does not decide
// whether this permission is sufficient to execute a particular operation.
func (s Snapshot) Can(r Request, p accessgo.Permission) bool {
	return s.request == r && s.policy.Can(s.placement, p)
}

// ErrInvalid intentionally does not report paths, SQL, identities or records.
var ErrInvalid = errors.New("invalid or unsupported access fixture or request")

// Load returns a zero, denying snapshot on every failure. Supply a trusted
// closed fixture and its separately recorded checksum, never a running store.
func Load(ctx context.Context, r Request) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if !r.valid() {
		return Snapshot{}, ErrInvalid
	}
	result, err := load(ctx, r)
	if ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}
	if err != nil {
		return Snapshot{}, ErrInvalid
	}
	return result, nil
}
