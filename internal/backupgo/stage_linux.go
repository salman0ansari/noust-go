// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux && (amd64 || arm64)

package backupgo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"syscall"
)

// Strict subset of internal/release/artifact_linux.go. No caller can
// change the destination name, root placement, limits or commit operation.
const (
	stageMaxStored  = 72 << 20
	stageMaxBytes   = 64 << 20
	stageMaxFile    = 16 << 20
	stageMaxEntries = 1024
)

func stageFits(plan Plan) bool {
	return plan.Files+plan.Directories <= stageMaxEntries && plan.DataBytes <= stageMaxBytes
}

// Only used internally to exercise storage failures in isolated tests.
type stageOps interface {
	sync(*os.File) error
	publish(*os.File) error
}

type nativeStageOps struct{}

func (nativeStageOps) sync(f *os.File) error { return f.Sync() }

func stageStatic(ctx context.Context, src io.Reader, want Expectation, dst string) (StageReceipt, error) {
	return stageWith(ctx, src, want, dst, nativeStageOps{})
}

func stageWith(ctx context.Context, src io.Reader, want Expectation, dst string, ops stageOps) (receipt StageReceipt, err error) {
	if err := ctx.Err(); err != nil {
		return StageReceipt{}, err
	}
	if want.Target != EmptyTarget {
		return StageReceipt{}, ErrTarget
	}
	if src == nil {
		return StageReceipt{}, ErrIO
	}
	root, err := appRoot(want.Domain, want.ID)
	if err != nil {
		return StageReceipt{}, err
	}
	if want.Artifact.SizeBytes < 1 || want.Artifact.SizeBytes > stageMaxStored {
		return StageReceipt{}, ErrLimit
	}
	if pin := want.Artifact.Checksum; len(pin) != sha256.Size*2 || strings.ToLower(pin) != pin {
		return StageReceipt{}, ErrIntegrity
	} else if _, err := hex.DecodeString(pin); err != nil {
		return StageReceipt{}, ErrIntegrity
	}
	parent, err := openStagingParent(dst)
	if err != nil {
		return StageReceipt{}, err
	}
	defer parent.Close()
	if syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil || !unchangedParent(parent, dst, false) {
		return StageReceipt{}, ErrStageConflict
	}

	// Own the precise bytes consumed by preflight. Never ask the original
	// reader to seek, reopen a pathname, or reuse a caller-owned byte slice.
	copyBuf := bytes.NewBuffer(make([]byte, 0, want.Artifact.SizeBytes+1))
	defer func() { clear(copyBuf.Bytes()) }()
	plan, err := PreflightStatic(ctx, io.TeeReader(&input{ctx: ctx, reader: src}, copyBuf), want)
	if err != nil {
		return StageReceipt{}, err
	}
	if !stageFits(plan) {
		return StageReceipt{}, ErrLimit
	}
	data := copyBuf.Bytes()
	sum := sha256.Sum256(data)
	if int64(len(data)) != want.Artifact.SizeBytes || hex.EncodeToString(sum[:]) != want.Artifact.Checksum {
		return StageReceipt{}, ErrIntegrity
	}
	if err := ctx.Err(); err != nil {
		return StageReceipt{}, err
	}
	if !unchangedParent(parent, dst, false) {
		return StageReceipt{}, ErrStageConflict
	}

	tree := &stageNode{}
	if err := tree.makeDir(parent, pendingName); err != nil {
		return StageReceipt{}, err
	}
	committed := false
	defer func() {
		if !committed && !tree.remove(parent, pendingName) {
			receipt = StageReceipt{}
			err = ErrStageCleanup
		}
	}()
	dir, err := tree.open(parent, pendingName)
	if err != nil {
		return StageReceipt{}, err
	}
	defer dir.Close()
	if err := tree.populate(ctx, dir, data, root, plan, ops); err != nil {
		return StageReceipt{}, err
	}
	receipt, err = tree.readback(ctx, dir, plan, ops)
	if err != nil {
		return StageReceipt{}, err
	}
	if !unchangedParent(parent, dst, true) || !tree.intact(parent, pendingName) {
		return StageReceipt{}, ErrStageConflict
	}
	if err := ctx.Err(); err != nil {
		return StageReceipt{}, err
	}
	if err := ops.publish(parent); err != nil {
		return StageReceipt{}, err
	}
	committed = true
	if err := ops.sync(parent); err != nil {
		return receipt, ErrStageSync
	}
	return receipt, nil
}

// Pass two uses the same bounded member decoder on the private, rehashed
// gzip bytes. Copy exactly the app entries counted in the first pass. The
// validated payload directory, manifest and record trailer are never staged.
func (tree *stageNode) populate(ctx context.Context, dir *os.File, data []byte, root string, plan Plan, ops stageOps) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return ErrFormat
	}
	defer gz.Close()
	gz.Multistream(false)
	r := io.LimitReader(gz, maxTarBytes)
	h, err := readHeader(r)
	if err != nil || h.Name != root || h.Typeflag != tar.TypeDir {
		return ErrMember
	}
	inventory := newTree(root)
	buf := make([]byte, 32<<10)
	for i := 0; i < plan.Files+plan.Directories; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err = readHeader(r)
		if err != nil {
			return ErrFormat
		}
		name, ok := strings.CutPrefix(h.Name, root+"/")
		if !ok {
			return ErrMember
		}
		if h.Size > stageMaxFile {
			return ErrLimit
		}
		if name == "index.html" && h.Size == 0 {
			return ErrMember
		}
		m := member{name: name, dir: h.Typeflag == tar.TypeDir, file: File{Size: h.Size}}
		if err = inventory.add(m); err != nil {
			return err
		}
		if err = tree.copyMember(ctx, dir, name, m, r, buf, ops); err != nil {
			return err
		}
		if err = padding(r, h.Size); err != nil {
			return err
		}
	}
	if !inventory.static() || inventory.plan.Files != plan.Files || inventory.plan.Directories != plan.Directories || inventory.plan.DataBytes != plan.DataBytes {
		return ErrStageChanged
	}
	return nil
}
