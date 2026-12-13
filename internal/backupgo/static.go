// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package backupgo writes and preflights a restricted, unsigned, unsealed
// Noust 2.0.0 static app archive. Only StageStatic opens a private disposable
// filesystem destination; no operation replaces or activates an application.
package backupgo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	Version               = "2.0.0"
	MaxFileBytes    int64 = 32 << 20
	MaxDataBytes    int64 = 128 << 20
	MaxArchiveBytes int64 = 144 << 20
	MaxFiles              = 2048
	MaxEntries            = 4096 // App descendants, including directories.
	maxPath               = 99   // Short USTAR names, including the app root, excluding directory slash.
	maxDepth              = 16
	maxTarBytes     int64 = 140 << 20
	maxManifest           = 2048
	payload               = "noust-backup"
	manifestName          = payload + "/manifest.json"
)

// Fixed errors deliberately omit source, archive member and target names,
// manifest values, storage errors, and any underlying I/O error strings.
var (
	ErrIdentity  = errors.New("invalid static backup identity")
	ErrTarget    = errors.New("refusing unknown, existing or schema-changing target")
	ErrLimit     = errors.New("static backup limit exceeded")
	ErrMember    = errors.New("unsupported or conflicting static member")
	ErrFormat    = errors.New("invalid or unsupported static archive")
	ErrManifest  = errors.New("static manifest does not match expectation")
	ErrIntegrity = errors.New("archive length or SHA-256 mismatch")
	ErrIO        = errors.New("static backup I/O failed")
)

// Identity uses the upstream local wall-clock strings. ID may have advanced
// beyond CreatedAt because Noust increments duplicate backup timestamps.
type Identity struct {
	Domain    string
	ID        string
	CreatedAt string
}

// File is a regular file relative to the app root. Contents must yield exactly
// Size bytes followed by EOF. The caller is responsible for selecting safe,
// immutable, non-secret input streams; file contents are not sanitized.
type File struct {
	Name     string
	Size     int64
	Contents io.Reader
}

// Artifact pins the compressed bytes. It is not a signed sidecar or proof of
// origin. Obtain both fields independently of the archive being inspected.
type Artifact struct {
	SizeBytes int64  `json:"size_bytes"`
	Checksum  string `json:"checksum"`
}

type TargetState uint8

const (
	UnknownTarget TargetState = iota
	EmptyTarget
	ExistingTarget
	SchemaChangedTarget
)

// Expectation pins the intended domain and backup ID. The caller declares
// target state; the preflight has no way to inspect or modify a real target.
type Expectation struct {
	Domain   string
	ID       string
	Artifact Artifact
	Target   TargetState
}

// Plan reports aggregate information only. Directories excludes the app root.
// A successful preflight is not authorization to extract, execute or roll back.
type Plan struct {
	Version     string `json:"manifest_version"`
	Files       int    `json:"files"`
	Directories int    `json:"directories"`
	DataBytes   int64  `json:"data_bytes"`
	Integrity   string `json:"integrity"`
}

var (
	domainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	hyphens     = regexp.MustCompile(`-+`)
	localStamp  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{6})?$`)
	component   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	reserved    = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\.|$)`)
)

func appRoot(domain, id string) (string, error) {
	if len(domain) > 253 || !strings.Contains(domain, ".") || strings.Trim(domain, "0123456789.") == "" {
		return "", ErrIdentity
	}
	for _, label := range strings.Split(domain, ".") {
		if !domainLabel.MatchString(label) {
			return "", ErrIdentity
		}
	}
	// _generate_backup_id replaces dots; domain_to_app_name also collapses dashes.
	stem := strings.ReplaceAll(domain, ".", "-")
	app := hyphens.ReplaceAllString(stem, "-")
	if len(app) > 64 || app == payload || app == "wasm-backup" || len(id)+len(".tar.gz") > 255 ||
		len(id) != len(stem)+16 || !strings.HasPrefix(id, stem+"_") {
		return "", ErrIdentity
	}
	t, err := time.Parse("20060102_150405", id[len(stem)+1:])
	if err != nil || t.Year() < 1 {
		return "", ErrIdentity
	}
	return app, nil
}

// Match BackupManager._create_locked's exact json.dumps(indent=2) field order.
// No optional payload directories or detached dump references are admitted.
func manifest(root string, id Identity) ([]byte, error) {
	if !localStamp.MatchString(id.CreatedAt) {
		return nil, ErrIdentity
	}
	t, err := time.Parse("2006-01-02T15:04:05", id.CreatedAt)
	if err != nil || t.Year() < 1 {
		return nil, ErrIdentity
	}
	return json.MarshalIndent(struct {
		Version   string    `json:"manifest_version"`
		ID        string    `json:"id"`
		Domain    string    `json:"domain"`
		Name      string    `json:"app_name"`
		Root      string    `json:"app_root"`
		Type      string    `json:"app_type"`
		Created   string    `json:"created_at"`
		Databases [0]string `json:"databases"`
		Globals   [0]string `json:"globals"`
		Volumes   [0]string `json:"volumes"`
	}{Version: Version, ID: id.ID, Domain: id.Domain, Name: root, Root: root, Type: "static", Created: id.CreatedAt}, "", "  ")
}

func matchManifest(data []byte, root string, want Expectation) error {
	var stamp struct {
		Created string `json:"created_at"`
	}
	if json.Unmarshal(data, &stamp) != nil {
		return ErrManifest
	}
	expected, err := manifest(root, Identity{Domain: want.Domain, ID: want.ID, CreatedAt: stamp.Created})
	// Exact bytes reject duplicate fields, extensions and ambiguous spellings.
	if err != nil || !bytes.Equal(data, expected) {
		return ErrManifest
	}
	return nil
}

type member struct {
	name string // relative, with no trailing slash
	dir  bool
	file File
}

// Python _add_tree walks sorted subdirectories depth first. Within each
// parent it emits directories first, then the parent's sorted regular files.
func (a member) before(b member) bool {
	pa := a.name[:strings.LastIndexByte(a.name, '/')+1]
	pb := b.name[:strings.LastIndexByte(b.name, '/')+1]
	if pa != pb {
		return strings.ReplaceAll(pa, "/", "\x00") < strings.ReplaceAll(pb, "/", "\x00")
	}
	if a.dir != b.dir {
		return a.dir
	}
	return a.name < b.name
}

type tree struct {
	root string
	seen map[string]member
	plan Plan
}

func newTree(root string) *tree {
	return &tree{root: root, seen: make(map[string]member)}
}

// Match BackupManager._detect_app_type for an in-place static tree. The
// manifest alone cannot turn a Node, Vite, Next or Python root into one.
func (t *tree) static() bool {
	for _, marker := range []string{"next.config.js", "next.config.mjs", "vite.config.js", "vite.config.ts", "requirements.txt", "pyproject.toml", "package.json"} {
		if _, ok := t.seen[marker]; ok {
			return false
		}
	}
	index, ok := t.seen["index.html"]
	return ok && !index.dir && index.name == "index.html"
}

// Register only canonical, case-portable paths. Reader requires every parent
// to have appeared as a directory; writer synthesizes those parents first.
func (t *tree) add(m member) error {
	if len(m.name) == 0 || len(m.name)+1+len(t.root) > maxPath || strings.Count(m.name, "/") >= maxDepth {
		return ErrMember
	}
	base := m.name
	if i := strings.LastIndexByte(m.name, '/'); i >= 0 {
		parent := m.name[:i]
		stored, ok := t.seen[strings.ToLower(parent)]
		if !ok || !stored.dir || stored.name != parent {
			return ErrMember
		}
		base = m.name[i+1:]
	}
	if !component.MatchString(base) || strings.HasSuffix(base, ".") || reserved.MatchString(base) {
		return ErrMember
	}
	key := strings.ToLower(m.name)
	if _, ok := t.seen[key]; ok {
		return ErrMember
	}
	if len(t.seen) >= MaxEntries {
		return ErrLimit
	}
	if m.dir {
		t.plan.Directories++
	} else {
		if m.file.Size < 0 || m.file.Size > MaxFileBytes || t.plan.Files >= MaxFiles || t.plan.DataBytes > MaxDataBytes-m.file.Size {
			return ErrLimit
		}
		t.plan.Files++
		t.plan.DataBytes += m.file.Size
	}
	t.seen[key] = m
	return nil
}

// Avoid infinite no-progress reads. Any non-EOF error invalidates the result
// even when it came with the last bytes and a higher layer consumed them.
type input struct {
	ctx    context.Context
	reader io.Reader
	failed bool
}

func (in *input) Read(p []byte) (int, error) {
	if err := in.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := in.reader.Read(p)
	if n < 0 || n > len(p) || (n == 0 && len(p) > 0 && err == nil) || (err != nil && err != io.EOF) {
		in.failed = true
		return 0, ErrIO
	}
	return n, err
}
