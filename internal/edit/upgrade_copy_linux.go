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
	errCopySource = errors.New("expected a pinned closed synthetic v15, v16 or v17 fixture and its exact SHA-256")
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

func upgradeCopyCLI(ctx context.Context, root, source, pin string, owners bool, out, stderr io.Writer) int {
	result, err := upgradeCopyWithProfile(ctx, root, source, pin, owners, nil)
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

// upgradeCopy creates an all-new, sibling output for an exact lab fixture.
// The optional observer belongs only to in-package tests, never CLI or env.
func upgradeCopy(ctx context.Context, root, source, pin string, observe func(string) error) (upgradeCopyReport, error) {
	return upgradeCopyWithProfile(ctx, root, source, pin, false, observe)
}

func upgradeCopyWithProfile(ctx context.Context, root, source, pin string, owners bool, observe func(string) error) (upgradeCopyReport, error) {
	empty := upgradeCopyReport{}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if !pathArgument(root) || !pathArgument(source) || filepath.Base(source) != "snapshot.db" ||
		filepath.Dir(root) != filepath.Dir(source) || root == source || strings.HasPrefix(filepath.Base(root), ".") {
		return empty, errPath
	}
	// The default path still declines unknown pins before touching disk.
	from := 17
	if !owners {
		from = upgrade.CopyFixtureVersion(pin)
		if from == 0 {
			return empty, errCopySource
		}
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
	sourceInfo, err := readCopySource(ctx, parent, pin, owners, original)
	defer func() { clear(original.Bytes()) }()
	if err != nil {
		return empty, err
	}
	var upgraded []byte
	var ownerProof upgrade.OwnerCopyProof
	if owners {
		upgraded, ownerProof, err = upgrade.MakeSyntheticV17OwnerCopy(ctx, original.Bytes(), pin)
	} else {
		upgraded, err = upgrade.MakeFixtureCopy(ctx, original.Bytes())
	}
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
		// The name no longer identifies an owned directory we can prove.
		// Do not remove or look inside an unproven staging entry.
		return empty, errPath
	}
	defer staged.Close()
	var outputDir, markerFile, outputFile *os.File
	defer func() {
		if stagedName != "" && copyDirectoryIs(parent, stagedName, staged) {
			// Remove only this invocation's proven inodes and only with
			// the expected file/directory operation. Never recurse.
			if outputDir != nil && copyDirectoryIs(staged, "state", outputDir) {
				discardCopyFile(outputDir, "noust.db", outputFile)
				_ = syscall.Rmdir(copyAt(staged, "state"))
			}
			discardCopyFile(staged, upgradeCopyMarker, markerFile)
			_ = syscall.Rmdir(copyAt(parent, stagedName))
		}
		for _, f := range []*os.File{outputFile, markerFile, outputDir} {
			if f != nil {
				_ = f.Close()
			}
		}
	}()

	if err := os.Mkdir(copyAt(staged, "state"), 0700); err != nil {
		return empty, errPublish
	}
	outputDir, err = openCopyChildDir(staged, "state")
	if err != nil {
		return empty, err
	}
	outputFile, err = writeSealedCopyFile(outputDir, "noust.db", upgraded)
	if err != nil {
		return empty, err
	}
	seal, err := copySeal(parent, staged, outputDir, from, root, pin, sha)
	if err != nil {
		return empty, err
	}
	markerFile, err = writeSealedCopyFile(staged, upgradeCopyMarker, seal)
	if err != nil {
		return empty, err
	}
	verify := upgrade.VerifyFixtureCopy
	if owners {
		verify = ownerProof.Verify
	} else if from == 15 {
		verify = upgrade.VerifyV15FixtureCopy
	}
	if err := verifyPreparedCopy(ctx, staged, outputDir, markerFile, outputFile, seal, sha, func(b []byte) error {
		return verify(ctx, b)
	}); err != nil {
		return empty, copyError(ctx, err)
	}
	if !copyParentIs(parent, root) || !copyDirectoryIs(parent, stagedName, staged) {
		return empty, errPath
	}
	visibleDB := filepath.Join(filepath.Dir(root), stagedName, "state", "noust.db")
	if !copyVisibleFileIs(outputDir, "noust.db", visibleDB, outputFile) {
		return empty, errPath
	}
	store, err := state.Open(visibleDB)
	if err != nil {
		return empty, errCopyVerify
	}
	inventoryOK := false
	if owners {
		inventoryOK = verifyOwnerCopyInventory(ctx, store, ownerProof)
	} else if from == 15 {
		inventoryOK = verifyV15CopyInventory(ctx, store)
	} else {
		_, err := store.GetApp(ctx, upgrade.CopyFixtureDomain)
		inventoryOK = err == nil
	}
	closeErr := store.Close()
	if !inventoryOK || closeErr != nil || !copyVisibleFileIs(outputDir, "noust.db", visibleDB, outputFile) {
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
	finalSource, err := readCopySource(ctx, parent, pin, owners, io.Discard)
	if err != nil {
		return empty, err
	}
	if !same(sourceInfo, finalSource) || sourceInfo.Mode() != finalSource.Mode() ||
		!copyParentIs(parent, root) || !copyDirectoryIs(parent, stagedName, staged) || !copyDirectoryIs(staged, "state", outputDir) {
		return empty, errPath
	}
	if err := verifyPreparedCopy(ctx, staged, outputDir, markerFile, outputFile, seal, sha, nil); err != nil {
		return empty, copyError(ctx, err)
	}
	if outputFile.Sync() != nil || markerFile.Sync() != nil || outputDir.Sync() != nil || staged.Sync() != nil {
		return empty, errPublish
	}
	if !copyParentIs(parent, root) || !copyDirectoryIs(parent, stagedName, staged) ||
		!copyDirectoryIs(staged, "state", outputDir) || !sameSealedCopyFile(staged, upgradeCopyMarker, markerFile) ||
		!sameSealedCopyFile(outputDir, "noust.db", outputFile) {
		return empty, errPath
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
	return upgradeCopyReport{Operation: "upgrade-copy", LocalOnly: true, From: from, To: upgrade.TargetVersion, SourceSHA256: pin, SHA256: sha}, nil
}

// Use the real Go inventory readers, not a fabricated v15 app. The exact
// ledger, role definitions and scope values were checked from closed bytes.
func verifyV15CopyInventory(ctx context.Context, store *state.Store) bool {
	apps, err := store.ListApps(ctx, state.AppFilter{})
	if err != nil || apps.Total != 0 || len(apps.Apps) != 0 {
		return false
	}
	teams, err := store.ListTeams(ctx)
	if err != nil || len(teams) != 1 || teams[0].ID != 1 || teams[0].Slug != "default" || teams[0].Role != nil {
		return false
	}
	projects, err := store.ListProjects(ctx, "")
	if err != nil || len(projects) != 1 || projects[0].ID != 1 || projects[0].TeamID != 1 ||
		projects[0].Team != "default" || projects[0].Slug != "default" ||
		len(projects[0].Environments) != 1 || projects[0].Environments[0] != "production" {
		return false
	}
	envs, err := store.ListEnvironments(ctx, "", "")
	return err == nil && len(envs) == 1 && envs[0].ID == 1 && envs[0].ProjectID == 1 &&
		envs[0].Team == "default" && envs[0].Project == "default" && envs[0].Slug == "production"
}

// The staged bytes already proved every owner value. The real native
// inventory readers must independently see the same counts and no app.
func verifyOwnerCopyInventory(ctx context.Context, store *state.Store, proof upgrade.OwnerCopyProof) bool {
	apps, err := store.ListApps(ctx, state.AppFilter{})
	if err != nil || apps.Total != 0 || len(apps.Apps) != 0 {
		return false
	}
	nTeams, nProjects, nEnvs := proof.Counts()
	teams, err := store.ListTeams(ctx)
	if err != nil || len(teams) != nTeams {
		return false
	}
	for _, team := range teams {
		if team.Role != nil || team.CreatedBy != nil {
			return false
		}
	}
	projects, err := store.ListProjects(ctx, "")
	if err != nil || len(projects) != nProjects {
		return false
	}
	for _, project := range projects {
		if project.CreatedBy != nil || len(project.Environments) < 1 {
			return false
		}
	}
	envs, err := store.ListEnvironments(ctx, "", "")
	return err == nil && len(envs) == nEnvs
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

func knownCopyFile(dir *os.File, name string, held *os.File) (os.FileInfo, bool) {
	if held == nil {
		return nil, false
	}
	before, err := held.Stat()
	after, err2 := os.Lstat(copyAt(dir, name))
	p, err3 := dir.Stat()
	valid := func(fi os.FileInfo) bool {
		return fi.Mode().IsRegular() && info(fi).Uid == uint32(os.Geteuid()) &&
			info(fi).Dev == info(p).Dev && info(fi).Nlink == 1
	}
	if err != nil || err2 != nil || err3 != nil || !valid(before) || !valid(after) || !same(before, after) {
		return nil, false
	}
	return after, true
}

func sameSealedCopyFile(dir *os.File, name string, held *os.File) bool {
	fi, ok := knownCopyFile(dir, name, held)
	return ok && fi.Mode() == 0400
}

func copyVisibleFileIs(dir *os.File, name, visible string, held *os.File) bool {
	a, ok := knownCopyFile(dir, name, held)
	b, err := privateFile(visible, 0400)
	return ok && a.Mode() == 0400 && err == nil && same(a, b)
}

func discardCopyFile(dir *os.File, name string, held *os.File) {
	if _, ok := knownCopyFile(dir, name, held); ok {
		_ = syscall.Unlink(copyAt(dir, name))
	}
}

func readCopySource(ctx context.Context, parent *os.File, pin string, owners bool, to io.Writer) (os.FileInfo, error) {
	path := copyAt(parent, "snapshot.db")
	p, err := parent.Stat()
	a, err2 := os.Lstat(path)
	if err != nil || err2 != nil || !noSidecars(path) || info(p).Dev != info(a).Dev || a.Mode() != 0400 && a.Mode() != 0600 {
		return nil, errPath
	}
	mode := a.Mode()
	limit := maxBytes
	if owners {
		if mode != 0400 {
			return nil, errPath
		}
		limit = upgrade.MaxOwnerCopyBytes
	}
	got, err := streamBound(ctx, path, mode, limit, to)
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

// On failure, a nonnil handle is still an ownership witness for cleanup.
// On success the write handle is closed and only a read descriptor is held.
func writeSealedCopyFile(dir *os.File, name string, data []byte) (*os.File, error) {
	path := copyAt(dir, name)
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, errPublish
	}
	if _, ok := knownCopyFile(dir, name, w); !ok {
		_ = w.Close()
		return nil, errPath
	}
	n, err := w.Write(data)
	if err != nil || n != len(data) || w.Chmod(0400) != nil || w.Sync() != nil {
		return w, errPublish
	}
	held, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return w, errPublish
	}
	before, ok := knownCopyFile(dir, name, w)
	after, err := held.Stat()
	if !ok || err != nil || after.Mode() != 0400 || !same(before, after) {
		_ = held.Close()
		return w, errPath
	}
	if w.Close() != nil {
		return held, errPublish
	}
	return held, nil
}

func copySeal(parent, root, dir *os.File, from int, dest, sourceSHA, outSHA string) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "noust-upgrade-copy-v1 %d %d\n", from, upgrade.TargetVersion)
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

func verifyPreparedCopy(ctx context.Context, root, state, markerFile, outputFile *os.File, seal []byte, sha string, verify func([]byte) error) error {
	if !only(copyAt(root, "."), upgradeCopyMarker, "state") || !only(copyAt(state, "."), "noust.db") ||
		!copyDirectoryIs(root, "state", state) || !sameSealedCopyFile(root, upgradeCopyMarker, markerFile) ||
		!sameSealedCopyFile(state, "noust.db", outputFile) {
		return errCopyVerify
	}
	var markerBytes bytes.Buffer
	markerInfo, err := markerFile.Stat()
	if err != nil || markerInfo.Size() != int64(len(seal)) {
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
	if err != nil || got != sha || verify != nil && verify(image.Bytes()) != nil ||
		!sameSealedCopyFile(root, upgradeCopyMarker, markerFile) || !sameSealedCopyFile(state, "noust.db", outputFile) {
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
