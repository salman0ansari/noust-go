// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package jobqueue

import (
	"bytes"
	"testing"
	"time"

	"github.com/salman0ansari/noust-go/internal/deployguard"
)

func TestTimedObservationDoesNotSampleOrMoveTheGuard(t *testing.T) {
	now := instant
	q, root := timedQueue(t, timedWindow(), &now)
	base := freezeBytes(t, root)
	ticks := 0
	q.timedClock = func() time.Time { ticks++; return now }
	at := instant.Add(time.Minute)
	x, err := q.ObserveTimed(bg, at)
	check(t, err)
	if x.At != at || x.ManualHold || x.Revision != 1 ||
		x.Decision.Kind != deployguard.Frozen || x.Decision.FreezeID == nil || *x.Decision.FreezeID != 1 ||
		ticks != 0 || !bytes.Equal(base, freezeBytes(t, root)) {
		t.Fatal("an observation changed guard state or used the injected clock")
	}
	// A later observation was not a future watermark or a grant.
	_, err = q.ReviewTimed(bg, freezeRequest(1), 1)
	check(t, err)
	if ticks != 1 {
		t.Fatal("the new review did not use the trusted clock")
	}
	_, err = q.ChangeFreeze(bg, freezeHold(1))
	check(t, err)
	x, err = q.ObserveTimed(bg, instant)
	check(t, err)
	if !x.ManualHold || x.Revision != 2 || x.Decision.Kind != deployguard.Frozen ||
		x.Decision.FreezeID != nil || ticks != 1 {
		t.Fatal("manual hold observation reported the timed gate or sampled time")
	}
}
