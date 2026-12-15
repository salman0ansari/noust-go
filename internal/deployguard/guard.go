// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package deployguard projects the deployment hold decision from a detached
// sample snapshot. It neither authorizes nor executes deployments.
package deployguard

import (
	"time"

	"github.com/salman0ansari/noust-go/internal/freezeschedule"
)

// Kind is the outcome of considering freeze and pause rules only.
type Kind string

const (
	Open   Kind = "open"
	Frozen Kind = "frozen"
	Paused Kind = "paused"
)

// Input samples the freeze rows, preview metadata, and rollout state at a
// caller-supplied time. Preview must come from the app's recorded parent, not
// a deployment request. Paused represents the presence of a pause time, not
// the presence of the actor. Missing app metadata does not imply Preview.
type Input struct {
	Domain    string
	Automatic bool
	Preview   bool
	Paused    bool
	PausedBy  *string
	Now       time.Time
	Rows      []freezeschedule.Row
}

// Decision is an observation, not permission to act. FreezeID is present
// only for Frozen; nil FreezeDomain with Frozen denotes server scope.
// PausedBy is present only for Paused when the snapshot supplied an actor.
type Decision struct {
	Kind         Kind    `json:"kind"`
	FreezeID     *int64  `json:"freeze_id"`
	FreezeDomain *string `json:"freeze_domain"`
	PausedBy     *string `json:"paused_by"`
}

// Evaluate mirrors the typed result of the pinned Python gate_for function.
// A preview bypasses this policy entirely. Otherwise freeze evaluation must
// succeed before Pause is considered, and Pause never affects a manual deploy.
// Missing or invalid non-preview freeze snapshots return an error, not Open.
func Evaluate(in Input) (Decision, error) {
	if in.Preview {
		return Decision{Kind: Open}, nil
	}

	freeze, err := freezeschedule.Evaluate(in.Rows, in.Domain, in.Now)
	if err != nil {
		return Decision{}, err
	}
	if freeze.ActiveID != nil {
		out := Decision{Kind: Frozen, FreezeID: freeze.ActiveID}
		for _, row := range in.Rows {
			if row.ID == *freeze.ActiveID {
				out.FreezeDomain = copyString(row.Domain)
				break
			}
		}
		return out, nil
	}

	if in.Automatic && in.Paused {
		return Decision{Kind: Paused, PausedBy: copyString(in.PausedBy)}, nil
	}
	return Decision{Kind: Open}, nil
}

func copyString(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
