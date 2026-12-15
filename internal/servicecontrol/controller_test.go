// SPDX-License-Identifier: AGPL-3.0-or-later

package servicecontrol

import (
	"context"
	"slices"
	"sync"
	"testing"
)

func answers(generation uint64) Script {
	return Script{Target: app, Generation: generation, Ownership: Owned, Gate: Accepted, Clear: Accepted, ActionReply: Accepted,
		Probes: Probes{Activity: Active, Boot: Disabled, Details: Accepted, Properties: Properties{State: Active, Phase: Running}}}
}

func trace(t *testing.T, r Result, steps ...Step) {
	t.Helper()
	if !slices.Equal(r.Trace, steps) {
		t.Fatalf("trace %v, want %v", r.Trace, steps)
	}
}

func TestRefusalIsNotConfirmation(t *testing.T) {
	for _, action := range []Action{Start, Stop, Restart, Enable, Disable} {
		initial := Record{Present: true, Status: Active, Enabled: action == Disable, Baseline: true, Pending: allChanges}
		c := controller(t, initial)
		s := answers(1)
		s.ActionReply = Negative
		r, err := exercise(t, c, decision(action, 1, 1), s)
		if err != ErrNegative || r.Outcome != Refused || r.Status != (Status{}) || r.Generation != 2 {
			t.Fatalf("negative action %d misreported: %+v, %v", action, r, err)
		}
		saved := initial
		switch action {
		case Start, Restart:
			trace(t, r, CheckOwnership, CheckStartGate, ClearFailure, RequestAction)
		case Stop:
			trace(t, r, CheckOwnership, RequestAction, RecordActivity)
			saved.Status = Inactive
		case Enable, Disable:
			trace(t, r, CheckOwnership, RequestAction, LookupBootRecord, RecordBoot)
			saved.Enabled = action == Enable
		}
		if r.Record != saved {
			t.Fatalf("recorded change lost: %+v", r.Record)
		}
		s = answers(2)
		if initial.Enabled {
			s.Probes.Boot = Enabled
		}
		seen, err := exercise(t, c, decision(Inspect, 2, 2), s)
		if err != nil || !seen.Status.Active || seen.Status.Enabled != initial.Enabled || seen.Record != saved {
			t.Fatal("recorded metadata incorrectly substituted for observations")
		}
	}
}

func TestGateAndRestartBaseline(t *testing.T) {
	initial := Record{Present: true, Status: Failed, Baseline: true, Pending: allChanges}
	c := controller(t, initial)
	s := answers(1)
	s.Gate = Negative
	held, err := exercise(t, c, decision(Restart, 1, 1), s)
	if err != ErrHeld || held.Outcome != Refused || held.Record != initial || held.Generation != 1 {
		t.Fatal("held restart had effects")
	}
	trace(t, held, CheckOwnership, CheckStartGate)
	s = answers(1)
	s.Clear = Negative
	s.Faults = WriteFault
	restarted, err := exercise(t, c, decision(Restart, 2, 1), s)
	if err != nil || restarted.Outcome != Confirmed || !restarted.ClearRejected ||
		restarted.MetadataFailures != WriteFault || restarted.Record.Status != Failed ||
		restarted.Record.Pending != Build|Container|Compose|PersistentPaths|Health|Hooks {
		t.Fatalf("incorrect restart projection: %+v", restarted)
	}
	trace(t, restarted, CheckOwnership, CheckStartGate, ClearFailure, RequestAction, RecordActivity, RefreshBaseline)
	s = answers(2)
	s.Faults = RefreshFault
	restarted, err = exercise(t, c, decision(Restart, 3, 2), s)
	if err != nil || restarted.MetadataFailures != RefreshFault || restarted.Record.Status != Active {
		t.Fatal("best-effort refresh changed action outcome")
	}
}

func TestAbsentAndOutOfScope(t *testing.T) {
	for _, ownership := range []Ownership{Absent, AbsentMarked, Foreign, Adopted, Shadowed, Reserved} {
		for action := Inspect; action <= Disable; action++ {
			c := controller(t, Record{})
			s := answers(1)
			s.Ownership = ownership
			r, err := exercise(t, c, decision(action, 1, 1), s)
			if ownership == Absent || ownership == AbsentMarked {
				switch action {
				case Stop, Disable:
					if err != nil || r.Outcome != NoChange {
						t.Fatal("teardown should be an absent no-op")
					}
				case Inspect:
					trace(t, r, CheckOwnership, ReadActivity, ReadBoot, ReadDetails, ReadSchedule)
					if err != nil || r.Status.Exists || !r.Status.Active || r.Status.Managed != (ownership == AbsentMarked) || r.Status.Complete {
						t.Fatal("missing installation suppressed status probes")
					}
					continue
				default:
					if err != ErrMissing || r.Outcome != Refused {
						t.Fatal("missing target accepted")
					}
				}
			} else if err != ErrOwnership || r.Outcome != Refused {
				t.Fatal("unowned service accepted")
			}
			trace(t, r, CheckOwnership)
			if r.Generation != 1 {
				t.Fatal("unexpected side effect")
			}
		}
	}
}

func TestUncertainNeedsFreshInspection(t *testing.T) {
	for _, lostClear := range []bool{true, false} {
		original := Record{Present: true, Status: Inactive, Baseline: true, Pending: Environment | Hooks}
		c := controller(t, original)
		s := answers(1)
		if lostClear {
			s.Clear = Lost
		} else {
			s.ActionReply = Lost
		}
		d := decision(Restart, 1, 1)
		r, err := exercise(t, c, d, s)
		if err != ErrUncertain || r.Outcome != Uncertain || !r.RequiresInspection || r.Generation != 2 || r.Record != original {
			t.Fatal("lost response became a known state")
		}
		if lostClear {
			trace(t, r, CheckOwnership, CheckStartGate, ClearFailure)
		} else {
			trace(t, r, CheckOwnership, CheckStartGate, ClearFailure, RequestAction)
		}
		if _, err := c.Prepare(bg, d); err != ErrStale {
			t.Fatal("automatic replay")
		}
		for action := Start; action <= Disable; action++ {
			if _, err := c.Prepare(bg, decision(action, 2, 2)); err != ErrInspect {
				t.Fatal("unresolved operation was retried")
			}
		}
		for i, edit := range []func(*Script){
			func(s *Script) { s.Probes.Details = Negative },
			func(s *Script) { s.Probes.Details = Lost },
			func(s *Script) { s.Probes.Activity = 0 },
			func(s *Script) { s.Probes.Properties.State = Failed },
			func(s *Script) { s.Probes.Boot = 0 },
			func(s *Script) { s.Probes.Properties.Phase = 0 },
			func(s *Script) { s.Ownership = Absent },
		} {
			partial := answers(2)
			edit(&partial)
			p, err := exercise(t, c, decision(Inspect, uint64(i+2), 2), partial)
			if err != nil || p.Status.Complete || !p.RequiresInspection || p.Generation != 2 {
				t.Fatalf("partial inspection cleared quarantine: %+v", p)
			}
			trace(t, p, CheckOwnership, ReadActivity, ReadBoot, ReadDetails, ReadSchedule)
		}
		observed, err := exercise(t, c, decision(Inspect, 9, 2), answers(2))
		if err != nil || observed.RequiresInspection || !observed.Status.Complete || observed.Generation != 3 ||
			observed.Record != original || !observed.Status.Active {
			t.Fatal("fresh inspection did not preserve independent facts")
		}
		trace(t, observed, CheckOwnership, ReadActivity, ReadBoot, ReadDetails, ReadSchedule)
		if _, err := c.Prepare(bg, decision(Start, 10, 2)); err != ErrStale {
			t.Fatal("old generation unblocked")
		}
		next, err := exercise(t, c, decision(Stop, 10, 3), answers(3))
		if err != nil || next.Outcome != Confirmed {
			t.Fatal("fresh operator decision blocked")
		}
	}
}

func TestRefuseBeforeReservationOrDispatch(t *testing.T) {
	for _, change := range []func(*Target){
		func(a *Target) { a.TeamID = 0 }, func(a *Target) { a.ProjectID = 0 }, func(a *Target) { a.EnvironmentID = 0 },
		func(a *Target) { a.AppID = 0 }, func(a *Target) { a.ServiceID = 0 },
		func(a *Target) { a.Domain = "real.example.com" }, func(a *Target) { a.Domain = "Other.test" },
		func(a *Target) { a.Domain = "../invalid.test" },
	} {
		bad := app
		change(&bad)
		if _, err := New(bad, 1, Record{}); err != ErrBinding {
			t.Fatal("invalid fixture accepted")
		}
	}
	for _, record := range []Record{{Present: true}, {Present: true, Status: Reloading}, {Enabled: true}, {Pending: Build}, {Baseline: true, Pending: 1 << 15}} {
		if _, err := New(app, 1, record); err != ErrBinding {
			t.Fatal("invalid record accepted")
		}
	}
	c := controller(t, Record{})
	for _, edit := range []func(*Decision){
		func(d *Decision) { d.ActorID = 0 }, func(d *Decision) { d.Target.TeamID++ }, func(d *Decision) { d.Target.ProjectID++ },
		func(d *Decision) { d.Target.EnvironmentID++ }, func(d *Decision) { d.Target.AppID++ }, func(d *Decision) { d.Target.ServiceID++ },
		func(d *Decision) { d.Target.Domain = "other.test" }, func(d *Decision) { d.Granted = false },
		func(d *Decision) { d.Capability = 0 }, func(d *Decision) { d.Capability = ServerRead },
		func(d *Decision) { d.Action = Inspect }, func(d *Decision) { d.Action = 99 },
	} {
		bad := decision(Start, 1, 1)
		edit(&bad)
		if _, err := c.Prepare(bg, bad); err != ErrDenied {
			t.Fatal("wrong authorization")
		}
	}
	d := decision(Start, 1, 1)
	ticket, err := c.Prepare(bg, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prepare(bg, d); err != ErrBusy {
		t.Fatal("double reservation")
	}
	if _, err := controller(t, Record{}).Resolve(bg, ticket, d, answers(1)); err != ErrTicket {
		t.Fatal("borrowed ticket")
	}
	revoked := d
	revoked.Granted = false
	if r, err := c.Resolve(bg, ticket, revoked, answers(1)); err != ErrDenied || len(r.Trace) != 0 {
		t.Fatal("revocation ignored")
	}
	if _, err := c.Resolve(bg, ticket, d, answers(1)); err != ErrTicket {
		t.Fatal("denial did not consume ticket")
	}
	if _, err := c.Prepare(bg, d); err != ErrStale {
		t.Fatal("denied decision replayed")
	}
	for i, tc := range []struct {
		edit func(*Script)
		want error
	}{
		{func(s *Script) { s.Target.ServiceID++ }, ErrDenied},
		{func(s *Script) { s.Generation++ }, ErrStale},
		{func(s *Script) { s.Ownership = 0 }, ErrScript},
		{func(s *Script) { s.Gate = 0 }, ErrScript},
		{func(s *Script) { s.Clear = 0 }, ErrScript},
		{func(s *Script) { s.ActionReply = 0 }, ErrScript},
		{func(s *Script) { s.Faults = 1 << 5 }, ErrScript},
	} {
		s := answers(1)
		tc.edit(&s)
		r, err := exercise(t, c, decision(Start, uint64(i+2), 1), s)
		if err != tc.want || len(r.Trace) != 0 {
			t.Fatalf("bad replies reached effect: %+v, %v", r, err)
		}
	}
}

func TestCancelAndSingleResolution(t *testing.T) {
	c := controller(t, Record{})
	ctx, cancel := context.WithCancel(bg)
	cancel()
	d := decision(Start, 1, 1)
	if _, err := c.Prepare(ctx, d); err != context.Canceled {
		t.Fatal("late reservation")
	}
	ticket, err := c.Prepare(bg, d)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Resolve(ctx, ticket, d, answers(1)); err != context.Canceled || len(r.Trace) != 0 {
		t.Fatal("cancelled action ran")
	}
	if c.Cancel(ticket) != ErrTicket || c.Cancel(Ticket{}) != ErrTicket {
		t.Fatal("expired cancellation")
	}
	if _, err := c.Resolve(bg, Ticket{}, d, answers(1)); err != ErrTicket {
		t.Fatal("zero ticket")
	}
	d = decision(Start, 2, 1)
	ticket, err = c.Prepare(bg, d)
	if err != nil || c.Cancel(ticket) != nil {
		t.Fatal("cancel failed")
	}
	if _, err := c.Resolve(bg, ticket, d, answers(1)); err != ErrTicket {
		t.Fatal("cancelled decision replay")
	}
	d = decision(Start, 3, 1)
	ticket, err = c.Prepare(bg, d)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	outcomes := make(chan error, 16)
	for i := 0; i < cap(outcomes); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copyOfController := *c
			_, err := copyOfController.Resolve(bg, ticket, d, answers(1))
			outcomes <- err
		}()
	}
	wg.Wait()
	close(outcomes)
	wins := 0
	for err := range outcomes {
		if err == nil {
			wins++
		} else if err != ErrTicket {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("resolved %d times", wins)
	}
}
