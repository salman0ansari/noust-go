// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"syscall"
)

type nativeExportOps struct{}

func (nativeExportOps) sync(f *os.File) error { return f.Sync() }

func (nativeExportOps) publish(parent *os.File) error {
	switch publishPending(parent, exportName) {
	case nil:
		return nil
	case ErrStageConflict:
		return ErrExportConflict
	case ErrStageUnsupported:
		return ErrExportUnsupported
	default:
		return ErrIO
	}
}

func exportStatic(ctx context.Context, dst string, app Identity, files []File, roots [2]string) (ExportReceipt, error) {
	return exportWith(ctx, dst, app, files, roots, nativeExportOps{})
}

// Apply the narrower disposable restore limits before creating anything or
// consuming file streams. Use the writer's own canonical path rules, including
// implicit parent directories and case collisions, rather than another parser.
func exportProfile(app Identity, files []File) error {
	if !strings.HasSuffix(app.Domain, ".test") {
		return ErrIdentity
	}
	root, err := appRoot(app.Domain, app.ID)
	if err != nil {
		return err
	}
	if _, err := manifest(root, app); err != nil {
		return err
	}
	if len(files) > stageMaxEntries {
		return ErrLimit
	}
	var total int64
	for _, f := range files {
		if f.Size < 0 || f.Size > stageMaxFile || total+f.Size > stageMaxBytes {
			return ErrLimit
		}
		if f.Name == "index.html" && f.Size == 0 {
			return ErrMember
		}
		total += f.Size
	}
	members, err := prepare(root, files)
	if err != nil {
		return err
	}
	if len(members) > stageMaxEntries {
		return ErrLimit
	}
	return nil
}

func exportWith(ctx context.Context, dst string, app Identity, files []File, roots [2]string, ops stageOps) (receipt ExportReceipt, err error) {
	if err := ctx.Err(); err != nil {
		return ExportReceipt{}, err
	}
	if err := exportProfile(app, files); err != nil {
		return ExportReceipt{}, err
	}
	parent, layout, err := openExport(dst, roots)
	if err != nil {
		return ExportReceipt{}, err
	}
	defer parent.Close()
	if syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil || !layout.unchanged("") {
		return ExportReceipt{}, ErrExportConflict
	}
	if err := ctx.Err(); err != nil {
		return ExportReceipt{}, err
	}

	out, err := os.OpenFile(stagedChild(parent, pendingName), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return ExportReceipt{}, ErrExportConflict
	}
	info, err := out.Stat()
	if err != nil {
		out.Close()
		return ExportReceipt{}, ErrExportCleanup
	}
	n := stageNode{info: info}
	var in *os.File
	committed := false
	defer func() {
		if !committed {
			// Keep one descriptor open through unlink. If a rival moved
			// or linked our inode elsewhere, never chase the other name.
			held := out
			if held == nil {
				held = in
			}
			removed := n.remove(parent, pendingName)
			fi, statErr := held.Stat()
			if !removed || statErr != nil || fi.Sys().(*syscall.Stat_t).Nlink != 0 {
				receipt, err = ExportReceipt{}, ErrExportCleanup
			}
		}
		if in != nil {
			in.Close()
		}
		if out != nil {
			out.Close()
		}
	}()
	if !n.safe(parent, info) {
		return ExportReceipt{}, ErrExportConflict
	}
	pin, err := WriteStatic(ctx, out, app, files)
	if err != nil {
		return ExportReceipt{}, err
	}
	n.size = pin.SizeBytes
	if n.size > stageMaxStored {
		return ExportReceipt{}, ErrLimit
	}
	if ops.sync(out) != nil {
		return ExportReceipt{}, ErrIO
	}

	// Keep the identity pinned across writer close and the independent
	// readback. Never issue a receipt just from the bytes sent to gzip.
	in, err = n.open(parent, pendingName)
	if err != nil {
		return ExportReceipt{}, ErrExportConflict
	}
	closeErr := out.Close()
	out = nil
	if closeErr != nil {
		return ExportReceipt{}, ErrIO
	}
	before, err := in.Stat()
	if err != nil || before.Size() != pin.SizeBytes {
		return ExportReceipt{}, ErrIntegrity
	}
	want := Expectation{Domain: app.Domain, ID: app.ID, Target: EmptyTarget, Artifact: pin}
	plan, err := PreflightStatic(ctx, in, want)
	if err != nil {
		return ExportReceipt{}, err
	}
	if !stageFits(plan) {
		return ExportReceipt{}, ErrLimit
	}
	if !layout.unchanged(pendingName) || !n.intact(parent, pendingName) {
		return ExportReceipt{}, ErrExportConflict
	}
	after, err := in.Stat()
	if err != nil || before.Sys().(*syscall.Stat_t).Ctim != after.Sys().(*syscall.Stat_t).Ctim {
		return ExportReceipt{}, ErrExportConflict
	}
	if err := ctx.Err(); err != nil {
		return ExportReceipt{}, err
	}
	if err := ops.publish(parent); err != nil {
		return ExportReceipt{}, err
	}
	committed = true
	// Do not retry, unlink, or report a pre-commit cancellation past this
	// point. Hand out pins only for a synced, still-identifiable artifact.
	if ops.sync(parent) != nil || !confirmedExport(in, pin) ||
		!layout.unchanged(exportName) || !n.intact(parent, exportName) {
		return ExportReceipt{Plan: plan}, ErrExportSync
	}
	return ExportReceipt{Artifact: pin, Plan: plan}, nil
}

// Rename changes ctime. Compare fresh stamps around a bounded rehash of
// the held inode, not just its length and a caller-restorable mtime.
func confirmedExport(in *os.File, pin Artifact) bool {
	start, err := in.Stat()
	if err != nil || start.Size() != pin.SizeBytes {
		return false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(in, 0, pin.SizeBytes+1))
	if err != nil || n != pin.SizeBytes || hex.EncodeToString(h.Sum(nil)) != pin.Checksum {
		return false
	}
	end, err := in.Stat()
	return err == nil && start.Sys().(*syscall.Stat_t).Ctim == end.Sys().(*syscall.Stat_t).Ctim
}
