// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package servicecontrol

import (
	"context"
	"regexp"
	"sync"
)

var domain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)

const last = ^uint64(0)

// Copies share the same serialized reservation, sequence and uncertainty
// barrier. A reservation never travels between controllers.
type Controller struct{ state *session }
type Ticket struct{ reservation *Decision }

type session struct {
	mu                   sync.Mutex
	target               Target
	generation, sequence uint64
	pending              *Decision
	record               Record
	blocked              bool
}

func New(target Target, generation uint64, record Record) (*Controller, error) {
	if target.TeamID <= 0 || target.ProjectID <= 0 || target.EnvironmentID <= 0 || target.AppID <= 0 || target.ServiceID <= 0 ||
		len(target.Domain) > 253 || !domain.MatchString(target.Domain) || generation == 0 || generation == last ||
		(record.Present && (record.Status < Active || record.Status > Failed)) ||
		(!record.Present && (record.Status != 0 || record.Enabled)) || record.Pending & ^allChanges != 0 ||
		(!record.Baseline && record.Pending != 0) {
		return nil, ErrBinding
	}
	return &Controller{state: &session{target: target, generation: generation, record: record}}, nil
}

func (d Decision) permitted(target Target) bool {
	if !d.Granted || d.ActorID <= 0 || d.Target != target {
		return false
	}
	switch d.Action {
	case Inspect:
		return d.Capability == ServerRead
	case Start, Stop, Restart, Enable, Disable:
		return d.Capability == AppsOperate
	}
	return false
}

// Prepare reserves a strictly increasing operator request. It does not
// inspect or act. Revocation, cancellation and bad replies after this point
// all consume the sequence; the same decision cannot be prepared again.
func (c Controller) Prepare(ctx context.Context, d Decision) (Ticket, error) {
	s := c.state
	if s == nil || !d.permitted(s.target) {
		return Ticket{}, ErrDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Ticket{}, err
	}
	if s.pending != nil {
		return Ticket{}, ErrBusy
	}
	if d.Generation != s.generation || d.Sequence <= s.sequence ||
		(d.Action != Inspect && (d.Sequence == last || s.generation >= last-1)) {
		return Ticket{}, ErrStale
	}
	if s.blocked && d.Action != Inspect {
		return Ticket{}, ErrInspect
	}
	s.pending = &d
	s.sequence = d.Sequence
	return Ticket{reservation: s.pending}, nil
}

func (c Controller) Cancel(t Ticket) error {
	if c.state == nil || t.reservation == nil {
		return ErrTicket
	}
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != t.reservation {
		return ErrTicket
	}
	s.pending = nil
	return nil
}

// Resolve rechecks the operator's decision and consumes the ticket once.
// Context cancellation is checked before the atomic in-memory simulation;
// a lost response after an attempted effect is modeled explicitly by Lost.
func (c Controller) Resolve(ctx context.Context, t Ticket, fresh Decision, script Script) (Result, error) {
	if c.state == nil || t.reservation == nil {
		return Result{}, ErrTicket
	}
	s := c.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != t.reservation {
		return Result{}, ErrTicket
	}
	approved := *s.pending
	s.pending = nil
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if fresh != approved || !fresh.permitted(s.target) || script.Target != s.target {
		return Result{}, ErrDenied
	}
	if script.Generation != s.generation {
		return Result{}, ErrStale
	}
	if !script.valid(approved.Action) {
		return Result{}, ErrScript
	}

	r := Result{Generation: s.generation, RequiresInspection: s.blocked, Trace: []Step{CheckOwnership}}
	switch script.Ownership {
	case Absent, AbsentMarked:
		switch approved.Action {
		case Stop, Disable:
			r.Outcome = NoChange
			r.Record = s.record
			return r, nil
		case Inspect:
			// An absent installation is still probed. A live observation
			// and the manager's view of existence are independent.
		default:
			r.Outcome = Refused
			return r, ErrMissing
		}
	case Owned:
	default:
		r.Outcome = Refused
		return r, ErrOwnership
	}
	r.Record = s.record
	if approved.Action == Inspect {
		r.inspect(script)
		if s.blocked && r.Status.Complete {
			// Invalidate even a decision prepared elsewhere while the previous
			// outcome was uncertain. Recovery observes; it never retries.
			s.generation++
			r.Generation = s.generation
			s.blocked = false
			r.RequiresInspection = false
		}
		return r, nil
	}
	if approved.Action == Start || approved.Action == Restart {
		r.Trace = append(r.Trace, CheckStartGate)
		if script.Gate == Negative {
			r.Outcome = Refused
			return r, ErrHeld
		}
		r.Trace = append(r.Trace, ClearFailure)
		r.ClearRejected = script.Clear == Negative
		if script.Clear == Lost {
			return s.uncertain(r)
		}
	}
	r.Trace = append(r.Trace, RequestAction)
	if script.ActionReply == Lost {
		return s.uncertain(r)
	}
	s.generation++
	r.Generation = s.generation
	r.bookkeep(approved.Action, script)
	s.record = r.Record
	if script.ActionReply == Negative {
		r.Outcome = Refused
		return r, ErrNegative
	}
	r.Outcome = Confirmed
	return r, nil
}

func (s *session) uncertain(r Result) (Result, error) {
	s.generation++
	s.blocked = true
	r.Outcome = Uncertain
	r.Generation = s.generation
	r.RequiresInspection = true
	return r, ErrUncertain
}

func (s Script) valid(a Action) bool {
	if s.Ownership < Owned || s.Ownership > Reserved ||
		s.Faults & ^(ReadFault|WriteFault|RefreshFault) != 0 {
		return false
	}
	if s.Ownership != Owned && (a != Inspect || (s.Ownership != Absent && s.Ownership != AbsentMarked)) {
		return true
	}
	switch a {
	case Inspect:
		p := s.Probes
		return p.Activity <= Reloading && p.Boot <= Masked && p.Details >= Accepted && p.Details <= Lost &&
			p.Properties.State <= Reloading && p.Properties.Phase <= Exited
	case Start, Restart:
		if s.Gate == Negative {
			return true
		}
		if s.Gate != Accepted || s.Clear < Accepted || s.Clear > Lost {
			return false
		}
		if s.Clear == Lost {
			return true
		}
	}
	return s.ActionReply >= Accepted && s.ActionReply <= Lost
}

// A failed details read does not erase the two independent flags. A partial
// observation can be displayed but cannot clear an uncertainty barrier.
func (r *Result) inspect(s Script) {
	p := s.Probes
	r.Outcome = Inspected
	r.Trace = append(r.Trace, ReadActivity, ReadBoot, ReadDetails, ReadSchedule)
	r.Status = Status{
		Exists: s.Ownership == Owned, Managed: s.Ownership == Owned || s.Ownership == AbsentMarked,
		Active: p.Activity == Active, Enabled: p.Boot == Enabled, Scheduled: p.Scheduled,
	}
	if p.Details == Accepted {
		r.Status.Properties = p.Properties
		r.Status.Complete = s.Ownership == Owned && p.Activity != 0 && p.Boot != 0 &&
			p.Properties.State == p.Activity && p.Properties.Phase != 0
	}
}

// Match the Python manager's recording order, not the HTTP wrapper's
// unconditional success. A negative stop, enable or disable still attempts
// its saved metadata update. No metadata path changes the effect verdict.
func (r *Result) bookkeep(a Action, s Script) {
	record := &r.Record
	switch a {
	case Start, Restart, Stop:
		if a != Stop && s.ActionReply != Accepted {
			return
		}
		r.Trace = append(r.Trace, RecordActivity)
		if s.Faults&WriteFault != 0 {
			r.MetadataFailures |= WriteFault
		} else if record.Present {
			record.Status = Active
			if a == Stop {
				record.Status = Inactive
			}
		}
		if a == Restart {
			r.Trace = append(r.Trace, RefreshBaseline)
			if s.Faults&RefreshFault != 0 {
				r.MetadataFailures |= RefreshFault
			} else if record.Baseline {
				record.Pending &^= restartChanges
			}
		}
	case Enable, Disable:
		r.Trace = append(r.Trace, LookupBootRecord)
		if s.Faults&ReadFault != 0 {
			r.MetadataFailures |= ReadFault
			return
		}
		if !record.Present {
			return
		}
		r.Trace = append(r.Trace, RecordBoot)
		if s.Faults&WriteFault != 0 {
			r.MetadataFailures |= WriteFault
		} else {
			record.Enabled = a == Enable
		}
	}
}
