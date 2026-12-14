//go:build linux && (amd64 || arm64)

// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/salman0ansari/noust-go/internal/state"
	"github.com/salman0ansari/noust-go/internal/upgrade"
)

const upgradeStagePrefix = ".noust-upgrade-stage-"

var (
	errCopySource = errors.New("expected the exact closed synthetic v17 fixture and its SHA-256")
	errCopyExists = errors.New("upgrade-copy target must not exist")
	errCopyVerify = errors.New("could not verify the sealed standalone v18 copy")
	errCopySync   = errors.New("a complete copy may exist, but publication durability is unconfirmed")
)

type upgradeCopyReport struct {
	Operation    string `json:"operation"`
	LocalOnly    bool   `json:"local_only"`
	From         int    `json:"from"`
	To           int    `json:"to"`
	SourceSHA256 string `json:"source_sha256"`
	SHA256       string `json:"sha256"`
}

func upgradeCopyCLI(ctx context.Context, root, source, pin string, out, stderr io.Writer) int {
	result, err := upgradeCopy(ctx, root, source, pin, nil)
	if err == nil {
		if json.NewEncoder(out).Encode(result) == nil {
			return 0
		}
		fmt.Fprintln(stderr, "The copy was published, but its report could not be written.")
		return 1
	}
	switch err {
	case errPath, errLocked, errCopySource, errCopyExists, errCopyVerify, errCopySync,
		context.Canceled, context.DeadlineExceeded:
		fmt.Fprintln(stderr, err)
	default:
		fmt.Fprintln(stderr, "Could not prepare the private upgrade copy. The source was not modified.")
	}
	return 1
}

// upgradeCopy creates an all-new, sibling output for the exact lab fixture.
// The optional observer belongs only to in-package tests, never CLI or env.
func upgradeCopy(ctx context.Context, root, source, pin string, observe func(string) error) (upgradeCopyReport, error) {
	empty := upgradeCopyReport{}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if !pathArgument(root) || !pathArgument(source) || filepath.Base(source) != "snapshot.db" ||
		filepath.Dir(root) != filepath.Dir(source) || root == source || strings.HasPrefix(filepath.Base(root), ".") {
		return empty, errPath
	}
	// Decline unknown pins before opening anything at the supplied path.
	if pin != upgrade.CopyFixtureSHA256 {
		return empty, errCopySource
	}
	parent, err := openCopyParent(root)
	if err != nil {
		return empty, err
	}
	defer parent.Close()
	if syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return empty, errLocked
	}
	name := filepath.Base(root)
	if !copyAbsent(parent, name) {
		return empty, errCopyExists
	}
	original := &bytes.Buffer{}
	sourceInfo, err := readCopySource(ctx, parent, pin, original)
	defer func() { clear(original.Bytes()) }()
	if err != nil {
		return empty, err
	}
	upgraded, err := upgrade.MakeFixtureCopy(ctx, original.Bytes())
	if err != nil {
		return empty, copyError(ctx, errCopyVerify)
	}
	defer clear(upgraded)
	sha := copySHA(upgraded)

	// The random sibling has no advertised name until all verification and
	// file/directory syncs succeed. A crash can leave it unadvertised.
	pending, err := os.MkdirTemp(copyAt(parent, "."), upgradeStagePrefix)
	if err != nil {
		return empty, errPublish
	}
	stagedName := filepath.Base(pending)
	staged, err := openCopyChildDir(parent, stagedName)
	if err != nil {
		_ = os.Remove(pending)
		return empty, errPath
	}
	defer staged.Close()
	var outputDir *os.File
	defer func() {
		if stagedName != "" && copyDirectoryIs(parent, stagedName, staged) {
			// Never recurse into or remove unknown names.
			if outputDir != nil && copyDirectoryIs(staged, "state", outputDir) {
				_ = os.Remove(copyAt(outputDir, "noust.db"))
				_ = os.Remove(copyAt(staged, "state"))
			}
			_ = os.Remove(copyAt(staged, upgradeCopyMarker))
			_ = os.Remove(copyAt(parent, stagedName))
		}
		if outputDir != nil {
			_ = outputDir.Close()
		}
	}()

	if err := os.Mkdir(copyAt(staged, "state"), 0700); err != nil {
		return empty, errPublish
	}
	outputDir, err = openCopyChildDir(staged, "state")
	if err != nil {
		return empty, err
	}
	if err := writeSealedCopyFile(outputDir, "noust.db", upgraded); err != nil {
		return empty, err
	}
	seal, err := copySeal(parent, staged, outputDir, root, pin, sha)
	if err != nil {
		return empty, err
	}
	if err := writeSealedCopyFile(staged, upgradeCopyMarker, seal); err != nil {
		return empty, err
	}
	if err := verifyPreparedCopy(ctx, staged, outputDir, seal, sha, func(b []byte) error {
		return upgrade.VerifyFixtureCopy(ctx, b)
	}); err != nil {
		return empty, copyError(ctx, err)
	}
	if !copyParentIs(parent, root) || !copyDirectoryIs(parent, stagedName, staged) {
		return empty, errPath
	}
	visibleDB := filepath.Join(filepath.Dir(root), stagedName, "state", "noust.db")
	if !copyFileIs(outputDir, "noust.db", visibleDB) {
		return empty, errPath
	}
	store, err := state.Open(visibleDB)
	if err != nil {
		return empty, errCopyVerify
	}
	_, appErr := store.GetApp(ctx, upgrade.CopyFixtureDomain)
	closeErr := store.Close()
	if appErr != nil || closeErr != nil || !copyFileIs(outputDir, "noust.db", visibleDB) {
		return empty, copyError(ctx, errCopyVerify)
	}
	if outputDir.Sync() != nil || staged.Sync() != nil || parent.Sync() != nil {
		return empty, errPublish
	}
	if observe != nil {
		if err := observe("prepared"); err != nil {
			return empty, err
		}
	}
	// Verify the source's identity and exact original bytes again. A
	// same-UID uncooperative concurrent writer is outside this interface's
	// trust model; the pinned fixture, descriptors and no-replace still
	// prevent replacing user data or running SQL from other inputs.
	finalSource, err := readCopySource(ctx, parent, pin, io.Discard)
	if err != nil {
		return empty, err
	}
	if !same(sourceInfo, finalSource) || sourceInfo.Mode() != finalSource.Mode() ||
		!copyParentIs(parent, root) || !copyDirectoryIs(parent, stagedName, staged) || !copyDirectoryIs(staged, "state", outputDir) {
		return empty, errPath
	}
	if err := verifyPreparedCopy(ctx, staged, outputDir, seal, sha, nil); err != nil {
		return empty, copyError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := publishUpgradeCopy(parent, stagedName, name); err != nil {
		return empty, err
	}
	stagedName = ""
	// This is already a complete root. Do not destructively undo an
	// uncertain publication: never report success before parent fsync.
	if parent.Sync() != nil {
		return empty, errCopySync
	}
	if observe != nil {
		if err := observe("published"); err != nil {
			return empty, err
		}
	}
	return upgradeCopyReport{Operation: "upgrade-copy", LocalOnly: true, From: 17, To: upgrade.TargetVersion, SourceSHA256: pin, SHA256: sha}, nil
}

func copyError(ctx context.Context, fallback error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}

func copySHA(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func copyAt(dir *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
}

func copyAbsent(dir *os.File, child string) bool {
	_, err := os.Lstat(copyAt(dir, child))
	return errors.Is(err, os.ErrNotExist)
}

func openCopyParent(root string) (*os.File, error) {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() == 0 || os.Getgid() != os.Getegid() {
		return nil, errPath
	}
	dir, err := os.Open("/")
	if err != nil {
		return nil, errPath
	}
	var dirs []string
	if parent := filepath.Dir(root); parent != "/" {
		dirs = strings.Split(parent[1:], "/")
	}
	for _, child := range dirs {
		next, err := copyOpenDir(dir, child)
		dir.Close()
		if err != nil {
			return nil, errPath
		}
		dir = next
		fi, err := dir.Stat()
		if err != nil {
			dir.Close()
			return nil, errPath
		}
		m, uid := fi.Mode(), info(fi).Uid
		sticky := uid == 0 && m&os.ModeSticky != 0
		if uid != 0 && uid != uint32(os.Geteuid()) || !sticky && m.Perm()&0022 != 0 || m&(os.ModeSetuid|os.ModeSetgid) != 0 {
			dir.Close()
			return nil, errPath
		}
		for _, reserved := range []string{marker, upgradeCopyMarker, ".noust-go-static-v1", ".noust-go-static-pair-v2",
			".noust-static-job-lab-v1", ".noust-static-job-lab-v2", ".noust-go-install-v1"} {
			if !copyAbsent(dir, reserved) {
				dir.Close()
				return nil, errPath
			}
		}
	}
	fi, err := dir.Stat()
	if err != nil || !ownedCopyDir(fi) {
		dir.Close()
		return nil, errPath
	}
	return dir, nil
}

func copyOpenDir(dir *os.File, name string) (*os.File, error) {
	return os.OpenFile(copyAt(dir, name), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func ownedCopyDir(fi os.FileInfo) bool {
	return fi.Mode() == os.ModeDir|0700 && info(fi).Uid == uint32(os.Geteuid())
}

func openCopyChildDir(parent *os.File, name string) (*os.File, error) {
	f, err := copyOpenDir(parent, name)
	if err != nil {
		return nil, errPath
	}
	a, err := f.Stat()
	b, err2 := parent.Stat()
	if err != nil || err2 != nil || !ownedCopyDir(a) || info(a).Dev != info(b).Dev || !copyDirectoryIs(parent, name, f) {
		f.Close()
		return nil, errPath
	}
	return f, nil
}

func copyDirectoryIs(parent *os.File, name string, held *os.File) bool {
	a, err := held.Stat()
	b, err2 := os.Lstat(copyAt(parent, name))
	return err == nil && err2 == nil && ownedCopyDir(a) && ownedCopyDir(b) && os.SameFile(a, b)
}

func copyParentIs(held *os.File, root string) bool {
	reopened, err := openCopyParent(root)
	if err != nil {
		return false
	}
	defer reopened.Close()
	a, err := held.Stat()
	b, err2 := reopened.Stat()
	return err == nil && err2 == nil && os.SameFile(a, b)
}

func copyFileIs(parent *os.File, name, visible string) bool {
	a, err := privateFile(copyAt(parent, name), 0400)
	b, err2 := privateFile(visible, 0400)
	return err == nil && err2 == nil && same(a, b)
}

func readCopySource(ctx context.Context, parent *os.File, pin string, to io.Writer) (os.FileInfo, error) {
	path := copyAt(parent, "snapshot.db")
	p, err := parent.Stat()
	a, err2 := os.Lstat(path)
	if err != nil || err2 != nil || !noSidecars(path) || info(p).Dev != info(a).Dev || a.Mode() != 0400 && a.Mode() != 0600 {
		return nil, errPath
	}
	mode := a.Mode()
	got, err := stream(ctx, path, mode, to)
	if err != nil {
		return nil, copyError(ctx, errPath)
	}
	if got != pin {
		return nil, errCopySource
	}
	b, err := privateFile(path, mode)
	if err != nil || !same(a, b) || !noSidecars(path) {
		return nil, errPath
	}
	return b, nil
}

func writeSealedCopyFile(dir *os.File, name string, data []byte) error {
	w, err := os.OpenFile(copyAt(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errPublish
	}
	n, err := w.Write(data)
	if err != nil || n != len(data) || w.Chmod(0400) != nil || w.Sync() != nil {
		w.Close()
		return errPublish
	}
	if w.Close() != nil {
		return errPublish
	}
	return nil
}

func copySeal(parent, root, dir *os.File, dest, sourceSHA, outSHA string) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintln(&b, "noust-upgrade-copy-v1 17 18")
	for _, f := range []*os.File{parent, root, dir} {
		fi, err := f.Stat()
		if err != nil {
			return nil, errPath
		}
		s := info(fi)
		fmt.Fprintf(&b, "%x:%x:%x\n", s.Dev, s.Ino, s.Uid)
	}
	fmt.Fprintf(&b, "%s\n%s\n%s\n", copySHA([]byte(dest)), sourceSHA, outSHA)
	return b.Bytes(), nil
}

func verifyPreparedCopy(ctx context.Context, root, state *os.File, seal []byte, sha string, verify func([]byte) error) error {
	if !only(copyAt(root, "."), upgradeCopyMarker, "state") || !only(copyAt(state, "."), "noust.db") ||
		!copyDirectoryIs(root, "state", state) {
		return errCopyVerify
	}
	var markerBytes bytes.Buffer
	markerFile, err := privateFile(copyAt(root, upgradeCopyMarker), 0400)
	if err != nil || markerFile.Size() != int64(len(seal)) {
		return errCopyVerify
	}
	if _, err := stream(ctx, copyAt(root, upgradeCopyMarker), 0400, &markerBytes); err != nil ||
		!bytes.Equal(seal, markerBytes.Bytes()) {
		return errCopyVerify
	}
	var to io.Writer = io.Discard
	var image bytes.Buffer
	if verify != nil {
		to = &image
		defer func() { clear(image.Bytes()) }()
	}
	got, err := stream(ctx, copyAt(state, "noust.db"), 0400, to)
	if err != nil || got != sha || verify != nil && verify(image.Bytes()) != nil {
		return errCopyVerify
	}
	return nil
}

func publishUpgradeCopy(parent *os.File, from, to string) error {
	var trap uintptr = 316 // Linux amd64 renameat2.
	if runtime.GOARCH == "arm64" {
		trap = 276
	}
	a, err := syscall.BytePtrFromString(from)
	if err != nil {
		return errPath
	}
	b, err := syscall.BytePtrFromString(to)
	if err != nil {
		return errPath
	}
	const noReplace = 1
	fd := parent.Fd()
	_, _, errno := syscall.Syscall6(trap, fd, uintptr(unsafe.Pointer(a)), fd, uintptr(unsafe.Pointer(b)), noReplace, 0)
	runtime.KeepAlive(parent)
	switch errno {
	case 0:
		return nil
	case syscall.EEXIST, syscall.ENOTEMPTY:
		return errCopyExists
	default:
		return errPublish
	}
}
