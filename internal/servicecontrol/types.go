// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package servicecontrol models lifecycle ordering for a single synthetic
// application service. Its only effects are typed events and in-memory
// bookkeeping. There are no host adapters, callbacks, commands or unit names.
package servicecontrol

import "errors"

// Target is a trusted fixture binding, not an inference from recorded service
// metadata. Every ID is positive. Domain is a canonical synthetic .test name.
type Target struct {
	TeamID, ProjectID, EnvironmentID, AppID, ServiceID int64
	Domain                                             string
}

type Action uint8

const (
	Inspect Action = iota + 1
	Start
	Stop
	Restart
	Enable
	Disable
)

type Capability uint8

const (
	ServerRead Capability = iota + 1
	AppsOperate
)

// Decision is an already-resolved synthetic authorization. The caller
// checks its policy twice; this package only checks the exact binding.
type Decision struct {
	Target               Target
	ActorID              int64
	Sequence, Generation uint64
	Action               Action
	Capability           Capability
	Granted              bool
}

type Ownership uint8

const (
	Owned Ownership = iota + 1
	Absent
	AbsentMarked // no installation, but a positive ownership signal
	Foreign
	Shadowed
	Adopted
	Reserved
)

type Activity uint8

const (
	Active Activity = iota + 1
	Inactive
	Failed
	Activating
	Deactivating
	Reloading
)

type BootState uint8

const (
	Enabled BootState = iota + 1
	Disabled
	Static
	RuntimeOnly
	Masked
)

type Phase uint8

const (
	Running Phase = iota + 1
	Dead
	AutoRestart
	Exited
)

// Properties are optional details, never a replacement for the two
// independent activity and boot observations.
type Properties struct {
	State    Activity
	Phase    Phase
	Restarts uint32
}

type Probes struct {
	Activity   Activity
	Boot       BootState
	Details    Reply
	Properties Properties
	Scheduled  bool
}

type Status struct {
	Exists, Managed     bool
	Active, Enabled     bool
	Properties          Properties
	Scheduled, Complete bool
}

// Changes are flags only, never environment values, limits or file contents.
type Changes uint16

const (
	Environment Changes = 1 << iota
	Limits
	Mounts
	Sandbox
	Tuning
	Build
	Container
	Compose
	PersistentPaths
	Health
	Hooks
)
const (
	restartChanges = Environment | Limits | Mounts | Sandbox | Tuning
	allChanges     = restartChanges | Build | Container | Compose | PersistentPaths | Health | Hooks
)

// Record is bookkeeping, not observed health. The app baseline may exist
// independently of a stored service row. No data is persisted.
type Record struct {
	Present  bool
	Status   Activity
	Enabled  bool
	Baseline bool
	Pending  Changes
}

type Reply uint8

const (
	Accepted Reply = iota + 1
	Negative
	Lost
)

// Faults are simulated best-effort metadata failures. A service outcome
// is never inferred from a metadata write.
type Faults uint8

const (
	ReadFault Faults = 1 << iota
	WriteFault
	RefreshFault
)

// Script supplies inert replies only. Target and generation are checked
// against the trusted binding again, independently of the caller's grant.
type Script struct {
	Target                   Target
	Generation               uint64
	Ownership                Ownership
	Gate, Clear, ActionReply Reply
	Faults                   Faults
	Probes                   Probes
}

// Steps are operations observed at the manager boundary, not executable
// verbs. The effect at RequestAction is always the approved Decision.Action.
type Step uint8

const (
	CheckOwnership Step = iota + 1
	CheckStartGate
	ClearFailure
	RequestAction
	RecordActivity
	LookupBootRecord
	RecordBoot
	RefreshBaseline
	ReadActivity
	ReadBoot
	ReadDetails
	ReadSchedule
)

type Outcome uint8

const (
	Inspected Outcome = iota + 1
	NoChange
	Confirmed
	Refused
	Uncertain
)

// Result separates the effect verdict from the optional status projection
// and stored metadata. An unknown reply never grants a retry.
type Result struct {
	Outcome            Outcome
	Trace              []Step
	Generation         uint64
	Record             Record
	Status             Status
	RequiresInspection bool
	MetadataFailures   Faults
	ClearRejected      bool
}

var (
	ErrBinding   = errors.New("invalid synthetic service binding")
	ErrDenied    = errors.New("service decision refused")
	ErrStale     = errors.New("stale service generation or sequence")
	ErrBusy      = errors.New("a service decision is already reserved")
	ErrTicket    = errors.New("inactive service reservation")
	ErrInspect   = errors.New("complete service inspection required")
	ErrScript    = errors.New("invalid synthetic service replies")
	ErrMissing   = errors.New("service absent")
	ErrOwnership = errors.New("service not owned by this fixture")
	ErrHeld      = errors.New("service start gate refused")
	ErrNegative  = errors.New("service action declined")
	ErrUncertain = errors.New("service outcome unknown; inspect before another action")
)
