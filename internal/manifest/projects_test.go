// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"fmt"
	"strings"
	"testing"
)

func TestProjectDeclarations(t *testing.T) {
	const item = `{"team":"east","project":"shop"}`
	many := func(n int) string {
		var rows []string
		for i := 0; i < n; i++ {
			rows = append(rows, fmt.Sprintf(`{"team":"east","project":"shop%d","environments":["qa"]}`, i))
		}
		return `{"version":1,"projects":[` + strings.Join(rows, ",") + `]}`
	}
	manyEnvs := func(n int) string {
		var names []string
		for i := 0; i < n; i++ {
			names = append(names, fmt.Sprintf(`"test%d"`, i))
		}
		return `{"version":1,"projects":[{"team":"east","project":"books","environments":[` + strings.Join(names, ",") + `]}, {"team":"default","project":"shop","environments":["qa"]}]}`
	}
	for _, raw := range []string{
		`{"version":1,"projects":[` + item + `]}`,
		`{"version":1,"projects":[{"team":" EAST ","project":"SHOP","environments":[]},{"team":"default","project":"shop"}]}`,
		many(MaxEntries), manyEnvs(MaxEntries - 1),
	} {
		if !read(t, raw).ProjectsOnly() {
			t.Errorf("valid comparison refused: %.75s", raw)
		}
	}
	// All are legal ordinary manifest shapes. Reject, don't ignore, the
	// extra intent, normalized duplicates, nulls and selector look-alikes.
	for _, raw := range []string{
		`{"version":1}`,
		`{"version":1,"projects":[]}`,
		`{"version":1,"projects":[` + item + `],"applications":[]}`,
		`{"version":1,"projects":[` + item + `],"servers":null}`,
		`{"version":1,"projects":[` + item + `],"cron":[]}`,
		`{"version":1,"projects":[` + item + `],"placements":[]}`,
		`{"version":1,"projects":[` + item + `],"name":"not compared"}`,
		`{"version":1,"projects":[` + item + `,{"team":" EAST ","project":"Shop"}]}`,
		`{"version":1,"projects":[{"team":"east","project":"shop","name":"not compared"}]}`,
		`{"version":1,"projects":[{"team":"east","project":"shop","environments":null}]}`,
		`{"version":1,"projects":[{"team":"east","project":"shop","environments":["qa"," QA "]}]}`,
		`{"version":1,"projects":[{"team":"east","project":"booKs"}]}`,
		`{"version":1,"projects":[{"team":"east","project":"shop","environments":["qaK"]}]}`,
		many(MaxEntries + 1), manyEnvs(MaxEntries),
	} {
		if read(t, raw).ProjectsOnly() {
			t.Errorf("unscoped comparison allowed: %.75s", raw)
		}
	}
	if (*Document)(nil).ProjectsOnly() || (&Document{}).ProjectsOnly() {
		t.Fatal("invalid document")
	}
}
