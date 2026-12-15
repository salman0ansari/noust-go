// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"context"
	"os"
	"regexp"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

// Keep the timed selection fixture deliberately small. This is not the
// general prepare limit or a license to operate on a larger install.
const RehearsalPayloadMax = 512 << 10

var rehearsalChild = regexp.MustCompile(`^sample-[0-9]{2}$`)

// RehearsalPayload is the exact, detached prepared output that matched a
// newly rechecked build and reuse review. It contains no approval, path,
// store handle, dependency contents or runtime. Clear it after use.
type RehearsalPayload struct {
	sample   capture
	decision ReuseDecision
}

func (p *RehearsalPayload) String() string   { return "[private reviewed fixture payload]" }
func (p *RehearsalPayload) GoString() string { return p.String() }

func CaptureRehearsalPayload(ctx context.Context, in ReuseInput, expect string) (*RehearsalPayload, error) {
	if !ValidDigest(expect) {
		return nil, ErrReuseReview
	}
	decision, payload, err := observeReuse(ctx, in)
	if err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, ErrReuseReview
	}
	defer payload.Close()
	if decision.Status != ReuseStageable || decision.ReviewSHA256 != expect ||
		decision.Artifact == nil || decision.Artifact.Bytes > RehearsalPayloadMax {
		return nil, ErrReuseReview
	}
	// Take the exact bytes from the verified, held descriptor, not a
	// path opened again after approval. Recheck the capture's own pins.
	c, err := take(ctx, payload, false)
	if err != nil || c.artifact != *decision.Artifact {
		return nil, ErrReuseReview
	}
	return &RehearsalPayload{sample: c, decision: decision}, nil
}

func (p *RehearsalPayload) Decision() ReuseDecision {
	if p == nil || p.decision.Artifact == nil {
		return ReuseDecision{}
	}
	q := p.decision
	a := *q.Artifact
	q.Artifact = &a
	q.DependencyDirs = append([]string(nil), q.DependencyDirs...)
	return q
}

func (p *RehearsalPayload) Clear() {
	if p != nil {
		for _, e := range p.sample.entries {
			clear(e.data)
		}
		*p = RehearsalPayload{}
	}
}

// Materialize creates one fresh inert source sibling under the already held
// private parent. It never adopts an existing directory. The coordinator
// independently compares the source and staged copy with the same pins.
func (p *RehearsalPayload) Materialize(ctx context.Context, parent *os.File, name string) error {
	if ctx == nil || ctx.Err() != nil || p == nil || p.decision.Artifact == nil ||
		p.sample.artifact != *p.decision.Artifact || !rehearsalChild.MatchString(name) {
		return ErrReuseReview
	}
	if _, err := protectedpath.CaptureParent(parent); err != nil {
		return ErrRoot
	}
	if os.Mkdir(child(parent, name), 0700) != nil {
		return ErrRoot
	}
	f, err := leaf(parent, name, true, true)
	if err != nil {
		return ErrRoot
	}
	defer f.Close()
	if err := p.sample.materialize(ctx, f); err != nil {
		return err
	}
	if f.Sync() != nil || parent.Sync() != nil {
		return ErrRoot
	}
	return ctx.Err()
}
