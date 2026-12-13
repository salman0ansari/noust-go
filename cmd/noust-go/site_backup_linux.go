// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/salman0ansari/noust-go/internal/backupgo"
	"github.com/salman0ansari/noust-go/internal/release"
)

// Syntax only. The writer independently checks the path, identities,
// ownership, modes, ancestry, emptiness and no-replace publication.
func siteBackupPath(path string) bool {
	return len(path) < 4000 && strings.HasPrefix(path, "/tmp/") && filepath.Clean(path) == path &&
		!strings.ContainsAny(path, "\x00\n\r") && filepath.Base(path) == "site.tar.gz" &&
		strings.HasPrefix(filepath.Base(filepath.Dir(path)), "noust-export-")
}

type siteBackupReceipt struct {
	Operation    string `json:"operation"`
	LocalOnly    bool   `json:"local_only"`
	Activated    bool   `json:"activated"`
	Domain       string `json:"domain"`
	ID           string `json:"id"`
	Current      string `json:"current"`
	InventorySHA string `json:"inventory_sha256"`
	ReleaseSHA   string `json:"release_sha256"`
	IndexSHA     string `json:"index_sha256"`
	IndexBytes   int64  `json:"index_bytes"`
	backupgo.Artifact
	backupgo.Plan
}

func exportSiteBackup(ctx context.Context, req siteOptions, indexBytes int64, selected []release.SiteFile, out, stderr io.Writer) int {
	if ctx.Err() != nil || out == nil || len(selected) == 0 {
		fmt.Fprintln(stderr, "Private backup unavailable.")
		return 1
	}
	files := make([]backupgo.File, len(selected))
	for i, f := range selected {
		files[i] = backupgo.File{Name: f.Name, Size: int64(len(f.Data)), Contents: bytes.NewReader(f.Data)}
	}
	// These wall-clock labels are not globally unique. This local format
	// has no registry. The exact archive checksum and size are required.
	now := time.Now().UTC()
	f := req.facts
	identity := backupgo.Identity{
		Domain:    f.Domain,
		ID:        strings.ReplaceAll(f.Domain, ".", "-") + "_" + now.Format("20060102_150405"),
		CreatedAt: now.Format("2006-01-02T15:04:05"),
	}
	roots := [2]string{req.pin.Root, req.workspace.Root}
	saved, err := backupgo.ExportStatic(ctx, req.output, identity, files, roots)
	if err != nil {
		switch {
		case errors.Is(err, backupgo.ErrExportSync):
			fmt.Fprintln(stderr, "Archive may exist but durability is uncertain. Inspect the private directory; do not retry in place.")
		case errors.Is(err, backupgo.ErrExportCleanup):
			fmt.Fprintln(stderr, "Unpublished data may remain. Inspect the private directory; do not retry in place.")
		case errors.Is(err, backupgo.ErrExportUnsupported), errors.Is(err, backupgo.ErrExportConflict):
			fmt.Fprintln(stderr, "Use a new, empty, owner-private Linux export directory outside both workspaces.")
		default:
			fmt.Fprintln(stderr, "Cannot export this static fixture. Check the supported archive profile and private destination.")
		}
		return 1
	}
	// The file and its parent are synced. A lost report is not a rollback.
	receipt := siteBackupReceipt{
		Operation: "backup-local", LocalOnly: true, Domain: f.Domain, ID: identity.ID,
		InventorySHA: f.InventorySHA, Current: f.Current, ReleaseSHA: f.Tree, IndexSHA: f.Index,
		IndexBytes: indexBytes, Artifact: saved.Artifact, Plan: saved.Plan,
	}
	data, err := json.Marshal(receipt)
	if err == nil {
		data = append(data, '\n')
		if n, err := out.Write(data); err == nil && n == len(data) {
			return 0
		}
	}
	fmt.Fprintln(stderr, "Archive created but report unavailable. Inspect the private directory; do not retry in place.")
	return 1
}
