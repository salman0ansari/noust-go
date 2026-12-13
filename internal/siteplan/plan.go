// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package siteplan previews a single synthetic static server from declared
// release facts. It does not discover files, authorize, install or serve.
package siteplan

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// Owner names an already authorized synthetic project and environment.
type Owner struct {
	ProjectID     int64 `json:"project_id"`
	EnvironmentID int64 `json:"environment_id"`
}

// Directory is a closed choice, never a caller-supplied filesystem path.
type Directory string

const (
	Public Directory = "public"
	Dist   Directory = "dist"
	Build  Directory = "build"
	WWW    Directory = "www"
	HTML   Directory = "html"
	Root   Directory = "."
)

// Site describes one reviewed release. Indexed is a set of directories
// containing a verified index.html. Publish, when nonempty, overrides detection
// and must itself appear in Indexed. No fields are inferred from the host.
type Site struct {
	Owner     Owner       `json:"owner"`
	Domain    string      `json:"domain"`
	ReleaseID string      `json:"release_id"`
	Indexed   []Directory `json:"indexed"`
	Publish   Directory   `json:"publish,omitempty"`
}

// Plan is a review artifact only. Listen and Root are synthetic literals, not
// instructions to open a socket, access a file or apply a configuration.
type Plan struct {
	PreviewOnly  bool      `json:"preview_only"`
	Owner        Owner     `json:"owner"`
	Domain       string    `json:"domain"`
	ReleaseID    string    `json:"release_id"`
	Directory    Directory `json:"directory"`
	Root         string    `json:"root"`
	Listen       string    `json:"listen"`
	Nginx        string    `json:"nginx"`
	ReviewSHA256 string    `json:"review_sha256"`
}

var (
	ErrInvalid  = errors.New("invalid static preview fixture")
	ErrNoIndex  = errors.New("static preview requires a verified index")
	ErrMismatch = errors.New("static preview differs from the supplied release facts")

	domainRE  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+test$`)
	releaseRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-(?:[a-f0-9]{7}|nogit)(?:-[1-9][0-9]{0,5})?$`)
)

func validRelease(id string) bool {
	if len(id) > 30 || !releaseRE.MatchString(id) {
		return false
	}
	stamp, err := time.Parse("20060102-150405", id[:15])
	return err == nil && stamp.Year() > 0
}

// Match StaticDeployer._detect_static_dir, then require health_check to pass.
// The mask also commits the review to every declared index, not just the winner.
func selectDirectory(s Site) (Directory, uint8, error) {
	order := [...]Directory{Public, Dist, Build, WWW, HTML, Root}
	if len(s.Indexed) > len(order) || (s.Publish != "" && !slices.Contains(order[:], s.Publish)) {
		return "", 0, ErrInvalid
	}
	var mask uint8
	for _, dir := range s.Indexed {
		i := slices.Index(order[:], dir)
		if i < 0 || mask&(1<<i) != 0 {
			return "", 0, ErrInvalid
		}
		mask |= 1 << i
	}
	for i, dir := range order {
		if mask&(1<<i) != 0 && (s.Publish == "" || s.Publish == dir) {
			return dir, mask, nil
		}
	}
	return "", 0, ErrNoIndex
}

// Preview rejects invalid data before formatting anything. Only validated
// ASCII labels and enum literals can cross into the Nginx grammar.
func Preview(s Site) (Plan, error) {
	if s.Owner.ProjectID < 1 || s.Owner.EnvironmentID < 1 ||
		len(s.Domain) > 253 || !domainRE.MatchString(s.Domain) || !validRelease(s.ReleaseID) {
		return Plan{}, ErrInvalid
	}
	dir, mask, err := selectDirectory(s)
	if err != nil {
		return Plan{}, err
	}
	root := "/__noust_preview__/sites/" + s.Domain + "/current"
	if dir != Root {
		root += "/" + string(dir)
	}
	p := Plan{
		PreviewOnly: true, Owner: s.Owner, Domain: s.Domain, ReleaseID: s.ReleaseID,
		Directory: dir, Root: root, Listen: listen, Nginx: render(s.Domain, root),
	}
	// Versioned canonical fields. None can contain a NUL. The active path is
	// stable across releases, so bind the exact release and owner separately.
	h := sha256.New()
	fmt.Fprintf(h, "noust.static-preview.v1\x00%d\x00%d\x00%s\x00%s\x00%d\x00%s\x00%s\x00%s",
		s.Owner.ProjectID, s.Owner.EnvironmentID, s.Domain, s.ReleaseID, mask, s.Publish, dir, p.Nginx)
	p.ReviewSHA256 = fmt.Sprintf("%x", h.Sum(nil))
	return p, nil
}

// Verify compares every field against a fresh preview from independent,
// trusted facts. ReviewSHA256 is neither an authorization nor a content seal.
func Verify(s Site, p Plan) error {
	expected, err := Preview(s)
	if err != nil {
		return err
	}
	if p != expected {
		return ErrMismatch
	}
	return nil
}
