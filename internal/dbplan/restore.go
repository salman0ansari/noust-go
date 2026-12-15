// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package dbplan

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Use the upstream upload default and import expansion limit as hard local
// ceilings for every fixture. They are not general limits on Postgres data.
const (
	MaxDumpBytes     int64 = 10 << 30
	MaxExpandedBytes int64 = 256 << 30
	ScratchHeadroom  int64 = 64 << 20
	MaxCandidates          = 99
)

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Dump contains only detached evidence about one previously verified and
// restore-tested dump. Occupied covers the deterministic candidate family
// for Stamp, including both engine objects and names reserved by the ledger.
type Dump struct {
	ID               int64    `json:"id"`
	Owner            Owner    `json:"owner"`
	Domain           string   `json:"domain"`
	Engine           string   `json:"engine"`
	Version          string   `json:"version"`
	Database         string   `json:"database"`
	Stamp            string   `json:"stamp"` // YYYYMMDD_HHMMSS, no filename or wall clock.
	Verified         bool     `json:"verified"`
	RestoreTested    bool     `json:"restore_tested"`
	SHA256           string   `json:"sha256"`
	ObservedSHA256   string   `json:"observed_sha256"`
	Bytes            int64    `json:"bytes"`
	ObservedBytes    int64    `json:"observed_bytes"`
	ExpandedBytes    int64    `json:"expanded_bytes"`
	ScratchFreeBytes int64    `json:"scratch_free_bytes"`
	NamesComplete    bool     `json:"names_complete"`
	Occupied         []string `json:"occupied"`
}

// CopyTarget would get an unlinked record in the source scope. Username on
// Plan is the recorded source account, not a claim about engine-level grants.
type CopyTarget struct {
	Name                    string `json:"name"`
	ProjectID               int64  `json:"project_id"`
	EnvironmentID           int64  `json:"environment_id"`
	DumpID                  int64  `json:"dump_id"`
	Stamp                   string `json:"stamp"`
	Bytes                   int64  `json:"bytes"`
	ExpandedBytes           int64  `json:"expanded_bytes"`
	Isolated                bool   `json:"isolated"`
	Detached                bool   `json:"detached"`
	DiscardNewOnLoadFailure bool   `json:"discard_new_on_load_failure"`
}

func checkDump(p Plan, d Dump) error {
	if d.Owner != p.Owner || d.Domain != p.Domain || d.Database != p.Database || d.Engine != PostgreSQL {
		return ErrOwnership
	}
	if d.Version != p.RunningVersion {
		return ErrVersion
	}
	if !validID(d.ID) || len(d.Stamp) != 15 || !d.Verified || !d.RestoreTested ||
		len(d.SHA256) != 64 || !sha256Pattern.MatchString(d.SHA256) || d.SHA256 == strings.Repeat("0", 64) ||
		d.SHA256 != d.ObservedSHA256 || d.Bytes != d.ObservedBytes {
		return ErrDump
	}
	when, err := time.Parse("20060102_150405", d.Stamp)
	if err != nil || when.Year() == 0 {
		return ErrDump
	}
	if d.Bytes <= 0 || d.Bytes > MaxDumpBytes || d.ExpandedBytes < d.Bytes ||
		d.ExpandedBytes > MaxExpandedBytes || d.ScratchFreeBytes <= d.ExpandedBytes+ScratchHeadroom {
		return ErrCapacity
	}
	return nil
}

// Choose the first available DatabaseBackups.suggest_name candidate. Refuse a
// malformed set even if the first candidate is free. No random fallback.
func freeName(source, day string, occupied []string) (string, error) {
	if occupied == nil || len(occupied) > MaxCandidates {
		return "", ErrInventory
	}
	seen := make(map[string]bool, len(occupied))
	for _, name := range occupied {
		if len(name) > maxIdentifier || seen[name] {
			return "", ErrInventory
		}
		seen[name] = true
	}
	first := ""
	for attempt := 1; attempt <= MaxCandidates; attempt++ {
		suffix := "_restored_" + day
		if attempt > 1 {
			suffix += "_" + strconv.Itoa(attempt)
		}
		name := source[:min(len(source), maxIdentifier-len(suffix))] + suffix
		if seen[name] {
			delete(seen, name)
		} else if first == "" {
			first = name
		}
		if len(seen) == 0 && first != "" {
			return first, nil
		}
	}
	if len(seen) != 0 {
		return "", ErrInventory
	}
	return "", ErrOccupied
}

// PreviewRestoreCopy only considers a fresh name beside an intact source.
// There is no replace, superuser, arbitrary target, dump path or loader input.
func PreviewRestoreCopy(q Request, i Inventory, d Dump) (Plan, error) {
	s, err := inspect(q, i)
	if err != nil {
		return Plan{}, err
	}
	p := s.plan
	if !p.DatabaseExists || !s.attached || !s.role.OwnerRecorded || !d.NamesComplete {
		return Plan{}, ErrInventory
	}
	if err := checkDump(p, d); err != nil {
		return Plan{}, err
	}
	name, err := freeName(p.Database, d.Stamp[:8], d.Occupied)
	if err != nil {
		return Plan{}, err
	}
	p.Copy = &CopyTarget{
		Name: name, ProjectID: q.Owner.ProjectID, EnvironmentID: q.Owner.EnvironmentID,
		DumpID: d.ID, Stamp: d.Stamp, Bytes: d.Bytes, ExpandedBytes: d.ExpandedBytes,
		Isolated: true, Detached: true, DiscardNewOnLoadFailure: true,
	}
	p.Writes = []Mutation{CreateCopy, LoadIsolated, TrackDetachedCopy}
	return p, nil
}
