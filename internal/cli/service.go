// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"fmt"

	"github.com/salman0ansari/noust-go/internal/state"
)

// RequiresOwnedSnapshot lets the entry point apply extra ownership checks
// to both sensitive reports, even when global flags precede the command.
func RequiresOwnedSnapshot(args []string) bool {
	c, _ := identify(args)
	return c.name == "service" || c.name == "drills"
}

func (c *command) serviceOption(key, value string) error {
	f := &c.service
	switch key {
	case "--app":
		if f.Domain != "" {
			return errUsage
		}
		domain, err := state.NormalizeDomainOwner(value)
		if err != nil {
			return errDomain
		}
		f.Domain = domain
	case "--status":
		if f.Status != "" || (value != "active" && value != "inactive" && value != "failed") {
			return errUsage
		}
		f.Status = value
	case "--enabled":
		if f.Enabled != nil || (value != "yes" && value != "no") {
			return errUsage
		}
		enabled := value == "yes"
		f.Enabled = &enabled
	default:
		return errUsage
	}
	return nil
}

func recordedServices(ctx context.Context, db *state.Store, filter state.ServiceFilter) (any, report, error) {
	var r report
	items, err := db.ListRecordedServices(ctx, filter)
	if err != nil {
		return nil, r, err
	}
	r.add("Recorded services: " + filter.Domain + " (snapshot, not live health)")
	if len(items) == 0 {
		r.add("No matching linked records.")
	} else {
		r.add("Name", "Enabled", "Recorded status")
		for _, item := range items {
			r.add(item.Name, yesNo(item.Enabled), item.Status)
		}
		r.add(fmt.Sprintf("Total: %d records", len(items)))
	}
	return object{"snapshot": true, "app": filter.Domain, "items": items}, r, nil
}
