// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

type drillQuery struct {
	domain string
	limit  int
}

// This exact plural leaf is read-only. In particular, a missing domain must
// never become a whole-inventory query or the upstream singular drill action.
func (c command) parseDrills(args []string) (command, error) {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		c.help = true
		return c, nil
	}
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		switch {
		case arg == "--json":
			if c.json {
				return c, errUsage
			}
			c.json = true
		case arg == "--limit" || strings.HasPrefix(arg, "--limit="):
			if c.drills.limit != 0 {
				return c, errUsage
			}
			_, value, inline := strings.Cut(arg, "=")
			if !inline {
				if len(args) == 0 {
					return c, errUsage
				}
				value, args = args[0], args[1:]
			}
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > state.MaxDrillLimit || strconv.Itoa(n) != value {
				return c, errUsage
			}
			c.drills.limit = n
		case strings.HasPrefix(arg, "-") || c.drills.domain != "":
			return c, errUsage
		default:
			domain, err := state.NormalizeDomainOwner(arg)
			if err != nil {
				return c, errDomain
			}
			c.drills.domain = domain
		}
	}
	if c.drills.domain == "" {
		return c, errUsage
	}
	if c.drills.limit == 0 {
		c.drills.limit = state.DefaultDrillLimit
	}
	return c, nil
}

func recordedDrills(ctx context.Context, db *state.Store, q drillQuery) (any, report, error) {
	var r report
	if db.StaticDemo() {
		return nil, r, state.ErrSchema
	}
	history, err := db.ListRecordedDrills(ctx, q.domain, q.limit)
	if err != nil {
		return nil, r, err
	}
	r.add("Recorded restore drills: " + history.Domain + " (snapshot)")
	r.add("Domain history only. Past ownership and current recoverability are unverified.")
	if history.LastOKID == nil {
		r.add("No recorded success for this domain in the snapshot.")
	} else {
		r.add(fmt.Sprintf("Latest recorded success by ID: #%d (finished %s)", *history.LastOKID, *history.LastOKAt))
	}
	if len(history.Items) == 0 {
		r.add("No recorded drills.")
	} else {
		r.add("ID", "Trigger", "Recorded result", "Started (UTC)", "Finished (UTC)", "Seconds")
		for _, item := range history.Items {
			result := "failed"
			if item.RecordedOK {
				result = "passed"
			}
			r.add(strconv.FormatInt(item.ID, 10), item.Trigger, result, item.StartedAt, item.FinishedAt,
				strconv.FormatFloat(item.DurationSeconds, 'f', -1, 64))
		}
	}
	return object{
		"snapshot": true, "scope": "domain_history", "historical_ownership_verified": false,
		"domain": history.Domain, "items": history.Items, "last_ok_id": history.LastOKID, "last_ok_at": history.LastOKAt,
	}, r, nil
}
