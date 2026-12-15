// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package jobqueue records typed, inert static-site jobs in a dedicated
// Linux SQLite lab. It does not deploy or run anything. The caller must
// authorize one project/environment before creating or opening its queue.
package jobqueue

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

type Kind string
type Status string

const (
	Deploy   Kind = "deploy"
	Update   Kind = "update"
	Rollback Kind = "rollback"

	Pending   Status = "pending"
	Running   Status = "running"
	Completed Status = "completed"
	Failed    Status = "failed"
	Cancelled Status = "cancelled"

	DefaultConcurrentBuilds = 2
	DefaultQueueLimit       = 25
	MaxRecords              = 4096
)

var (
	ErrLab        = errors.New("expected a dedicated, owner-private static job lab")
	ErrLocked     = errors.New("static queue already open")
	ErrClosed     = errors.New("static queue closed")
	ErrInvalid    = errors.New("invalid static job request")
	ErrDuplicate  = errors.New("static job ID already exists")
	ErrFull       = errors.New("static queue capacity reached")
	ErrIdle       = errors.New("no runnable static job")
	ErrUnknown    = errors.New("unknown static job")
	ErrTransition = errors.New("static job transition refused")
	ErrStore      = errors.New("static queue transaction did not complete")
)

func (s Status) State() string {
	switch s {
	case Pending:
		return "queued"
	case Completed:
		return "succeeded"
	case Running, Failed, Cancelled:
		return string(s)
	default:
		return ""
	}
}

type Owner struct {
	ProjectID     int64 `json:"project_id"`
	EnvironmentID int64 `json:"environment_id"`
}

type Limits struct {
	MaxConcurrentBuilds int
	QueueLimit          int
}

func (l Limits) defaults() Limits {
	if l.MaxConcurrentBuilds == 0 {
		l.MaxConcurrentBuilds = DefaultConcurrentBuilds
	}
	if l.QueueLimit == 0 {
		l.QueueLimit = DefaultQueueLimit
	}
	return l
}

func (l Limits) valid() bool {
	return l.MaxConcurrentBuilds >= 1 && l.MaxConcurrentBuilds <= 16 && l.QueueLimit >= 1 && l.QueueLimit <= 1000
}

// Request contains no commands, arguments, paths, URLs or free-form output.
// ReleaseID is a validated name, not a lookup or assurance it exists.
type Request struct {
	ID        string `json:"id"`
	Type      Kind   `json:"type"`
	Domain    string `json:"domain"`
	ReleaseID string `json:"release_id"`
}

type Job struct {
	Request
	Owner           Owner      `json:"owner"`
	Status          Status     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	CancelRequested bool       `json:"cancel_requested"`
	Activating      bool       `json:"activating"`
	Interrupted     bool       `json:"interrupted"`
}

type Filter struct {
	Domain string
	Status Status
	Limit  int
}

var (
	idPattern      = regexp.MustCompile("^[0-9a-f]{8}$")
	labelPattern   = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	releasePattern = regexp.MustCompile("^[0-9]{8}-[0-9]{6}-([a-f0-9]{7}|nogit)(-[1-9][0-9]*)?$")
)

func validDomain(domain string) bool {
	// This pilot is for synthetic sites, not production inventory.
	if len(domain) > 253 || !strings.HasSuffix(domain, ".test") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if !labelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

func (r Request) valid() bool {
	if r.Type != Deploy && r.Type != Update && r.Type != Rollback {
		return false
	}
	if !idPattern.MatchString(r.ID) || !validDomain(r.Domain) || len(r.ReleaseID) > 255 || !releasePattern.MatchString(r.ReleaseID) {
		return false
	}
	dt, err := time.Parse("20060102-150405", r.ReleaseID[:15])
	return err == nil && dt.Year() > 0
}
