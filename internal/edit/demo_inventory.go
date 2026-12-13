// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

// DemoPin identifies a reviewed synthetic generation explicitly. It cannot
// refer to the default configuration, live state or an ordinary import.
type DemoPin struct {
	Root, SHA256 string
}

func (p DemoPin) Valid() bool {
	return pathArgument(p.Root) && digest(p.SHA256)
}

// DemoOwners contains only the slug graph needed by the additive planner.
// No IDs, display names, filesystem locations, account data or timestamps.
type DemoOwners struct {
	Teams    map[string]bool
	Projects map[string][]string
}

// StaticOwners is a full, verified static-demo generation. A successful
// empty inventory has a non-nil Applications slice, never a missing one.
type StaticOwners struct {
	DemoOwners
	Applications []StaticIdentity
}

// StaticIdentity links one registered primary to its explicit owner slugs.
// There are no runtime, display, path, secret or numeric identifier fields.
type StaticIdentity struct {
	Domain, Team, Project, Environment string
}
