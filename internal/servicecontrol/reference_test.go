// SPDX-License-Identifier: AGPL-3.0-or-later

package servicecontrol

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"testing"
)

// Generated independently from the exact 7dc982b8 manager methods with
// inert call-site replacements. The projection and exclusions are documented
// in README.md. No Python interpreter or host inspection is used by this test.
const referenceSHA256 = "cf8a31174b2035401727893e3c7d50222868bda847821ad198e2f00118182b6e"

func TestPinnedManagerProjection(t *testing.T) {
	h := sha256.New()
	n := project(t, h)
	if got := fmt.Sprintf("%x", h.Sum(nil)); n != 3232 || got != referenceSHA256 {
		t.Fatalf("manager projection: %d rows, sha256=%s", n, got)
	}
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

func steps(trace []Step) string {
	text := ""
	for _, event := range trace {
		text += fmt.Sprint(event)
	}
	return text
}

func project(t *testing.T, out io.Writer) int {
	t.Helper()
	count := 0
	// Mixed-radix enumeration, last column varying fastest.
	for i := 0; i < 5*4*2*2*2*2*8; i++ {
		a := Start + Action(i/512)
		owner := Owned + Ownership(i/128%4)
		gate := Accepted + Reply(i/64%2)
		clear := Accepted + Reply(i/32%2)
		effect := Accepted + Reply(i/16%2)
		present := i/8%2 == 1
		faults := Faults(i % 8)
		initial := Record{Present: present, Enabled: present && a == Disable, Baseline: true, Pending: allChanges}
		if present {
			initial.Status = Failed
		}
		s := Script{Target: app, Generation: 1, Ownership: owner, Gate: gate, Clear: clear, ActionReply: effect, Faults: faults}
		c := controller(t, initial)
		r, err := exercise(t, c, decision(a, 1, 1), s)
		if (err != nil) != (r.Outcome == Refused) {
			t.Fatalf("unexpected refusal at %d: %v", i, err)
		}
		// A refusal before access to bookkeeping returns no saved data. Check
		// actual inert state, not the redacted outward-facing result.
		saved := c.state.record
		fmt.Fprintf(out, "%d,%d,%d,%d,%d,%d,%d,%d,%s,%d,%d,%d,%d,%d\n", a, owner, gate, clear, effect, bit(present), faults,
			r.Outcome, steps(r.Trace), saved.Status, bit(saved.Enabled), bit(r.ClearRejected), r.MetadataFailures, saved.Pending)
		count++
	}
	for i := 0; i < 4*7*6*2*2; i++ {
		owner := Owned + Ownership(i/168)
		p := Probes{Activity: Activity(i / 24 % 7), Boot: BootState(i / 4 % 6), Details: Accepted + Reply(i/2%2), Scheduled: i%2 == 1,
			Properties: Properties{State: Failed, Phase: AutoRestart, Restarts: 7}}
		s := Script{Target: app, Generation: 1, Ownership: owner, Probes: p}
		c := controller(t, Record{})
		r, err := exercise(t, c, decision(Inspect, 1, 1), s)
		if (err != nil) != (r.Outcome == Refused) {
			t.Fatalf("unexpected inspect refusal at %d: %v", i, err)
		}
		v := r.Status
		fmt.Fprintf(out, "%d,%d,%d,%d,%d,%d,%s,%d,%d,%d,%d,%d,%d,%d,%d\n", owner, p.Activity, p.Boot, p.Details, bit(p.Scheduled),
			r.Outcome, steps(r.Trace), bit(v.Exists), bit(v.Managed), bit(v.Active), bit(v.Enabled), v.Properties.State,
			v.Properties.Phase, v.Properties.Restarts, bit(v.Scheduled))
		count++
	}
	return count
}

var app = Target{TeamID: 1, ProjectID: 2, EnvironmentID: 3, AppID: 4, ServiceID: 5, Domain: "shop.example.test"}
var bg = context.Background()

func controller(t *testing.T, r Record) *Controller {
	t.Helper()
	c, err := New(app, 1, r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func decision(a Action, id, generation uint64) Decision {
	cap := AppsOperate
	if a == Inspect {
		cap = ServerRead
	}
	return Decision{Target: app, ActorID: 8, Sequence: id, Generation: generation, Action: a, Capability: cap, Granted: true}
}

func exercise(t *testing.T, c *Controller, d Decision, s Script) (Result, error) {
	t.Helper()
	ticket, err := c.Prepare(bg, d)
	if err != nil {
		t.Fatal(err)
	}
	return c.Resolve(bg, ticket, d, s)
}
