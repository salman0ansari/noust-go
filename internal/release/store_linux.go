// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxReleases      = 128
	marker           = ".noust-go-static-v1"
	pairedRootMarker = ".noust-go-static-pair-v2"
	pairingName      = ".paired-binding"
)

type record struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
	Served bool   `json:"served"`
}

type inventory struct {
	Current  string   `json:"current"`
	Releases []record `json:"releases"`
}

type store struct {
	inventory
	root, releases, served *os.File
	key                    []byte
	paired                 bool
	protected              *protectedPairIdentity // NRP4/NRP5; never inferred from disk.
	observeSwitch          func(string)           // Per-store, only set by in-package tests.
}

func initRoot(path string) error { return initRootKind(path, marker) }

func initRootKind(path, identity string) error { return initRootFenced(path, identity, "") }

func initRootFenced(path, identity, keyPrefix string) error {
	parent, err := walk(filepath.Dir(path), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	return initRootAt(parent, filepath.Base(path), identity, keyPrefix)
}

func initRootAt(parent *os.File, name, identity, keyPrefix string) error {
	if err := os.Mkdir(child(parent, name), 0700); err != nil {
		return errors.New("init requires a new directory under an existing, writable parent")
	}
	root, err := openChild(parent, name, true, true)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, d := range []string{"releases", "served"} {
		if err := os.Mkdir(child(root, d), 0700); err != nil {
			return err
		}
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	// Publish the root marker last. A partial init cannot be reused.
	if err := put(root, identity, keyPrefix+hex.EncodeToString(key[:])+"\n"); err != nil {
		return err
	}
	if err := root.Sync(); err != nil {
		return err
	}
	return parent.Sync()
}

func openStore(path string) (*store, error) {
	s, err := openStoreHandles(path)
	if err != nil {
		return nil, err
	}
	if err := s.load(false); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func openStoreHandles(path string) (*store, error) { return openStoreHandlesKind(path, false) }

func openStoreHandlesKind(path string, paired bool) (*store, error) {
	root, err := walk(path, true)
	if err != nil {
		return nil, err
	}
	return openStoreRoot(root, paired, "")
}

// openStoreRoot takes ownership of a pinned descriptor. The caller must name
// the expected profile; in particular legacy readers always require a bare key.
func openStoreRoot(root *os.File, paired bool, keyPrefix string) (*store, error) {
	s := &store{root: root, paired: paired}
	ok := false
	defer func() {
		if !ok {
			s.close()
		}
	}()
	fi, err := root.Stat()
	if err != nil || !safe(fi, true) {
		return nil, errUnsafe
	}
	// The directory itself is the common lock inode. Even plan and status
	// take it, so they cannot see a tentative, not-yet-healthy switch.
	if err := syscall.Flock(int(root.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.New("release root busy or locking unavailable")
	}
	identity := marker
	if paired {
		identity = pairedRootMarker
	}
	raw, err := readSmall(root, identity)
	raw, found := strings.CutPrefix(raw, keyPrefix)
	if err != nil || !found || len(raw) != 65 || raw[64] != '\n' || !digestRE.MatchString(raw[:64]) {
		return nil, errors.New("not a private noust-go static fixture; use release init on a new path")
	}
	s.key, _ = hex.DecodeString(raw[:64])
	if s.releases, err = openChild(root, "releases", true, true); err != nil {
		return nil, err
	}
	if s.served, err = openChild(root, "served", true, true); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *store) close() {
	for _, dir := range []*os.File{s.served, s.releases, s.root} {
		if dir != nil {
			dir.Close()
		}
	}
	clear(s.key)
}

// Bind checkpoints and successful-gate receipts to their root, role, id and
// digest. This detects corruption and transposition; the local owner holds
// the key, so this is not publisher authentication.
func (s *store) seal(kind, id, digest string) string {
	mac := hmac.New(sha256.New, s.key)
	fmt.Fprintf(mac, "%s\n%s\n%s\n", kind, id, digest)
	return digest + "\n" + hex.EncodeToString(mac.Sum(nil)) + "\n"
}

func (s *store) inspect(id string) (record, error) {
	dir, err := openChild(s.releases, id, true, true)
	if err != nil {
		return record{}, err
	}
	defer dir.Close()
	raw, err := readSmall(dir, checkpoint)
	if err != nil || len(raw) != 130 || !digestRE.MatchString(raw[:64]) ||
		!hmac.Equal([]byte(raw), []byte(s.seal("staged", id, raw[:64]))) {
		return record{}, errors.New("invalid release checkpoint")
	}
	r := record{ID: id, SHA256: raw[:64]}
	receipt, err := readSmall(s.served, id)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil || !hmac.Equal([]byte(receipt), []byte(s.seal("served", id, r.SHA256))) {
		return record{}, errors.New("invalid successful activation receipt")
	}
	r.Served = true
	return r, nil
}

func (s *store) current() (string, error) {
	path := child(s.root, "current")
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return "", errors.New("current must be a managed relative release link")
	}
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return "", errUnsafe
	}
	target, err := os.Readlink(path)
	id, ok := strings.CutPrefix(target, "releases/")
	if err != nil || !ok || !validID(id) {
		return "", errors.New("current is not a managed relative release link")
	}
	return id, nil
}

func (s *store) load(recovering bool) error {
	if s.protected != nil && !s.protectedPairMatches() {
		return ErrWorkspace
	}
	entries, err := storeNames(s.root, 10)
	if err != nil {
		return err
	}
	for _, name := range entries {
		switch name {
		case "current", "releases", "served":
		case marker:
			if s.paired {
				return errJournal
			}
		case pairedRootMarker, pairingName:
			if !s.paired {
				return errJournal
			}
		case switchJournalName, switchDraftName, switchLinkName, switchReceiptName, switchFallbackName:
			if !recovering {
				return errors.New("static switch recovery required")
			}
		default:
			return errors.New("unexpected entry in release root; use a clean fixture")
		}
	}
	current, err := s.current()
	if err != nil {
		return err
	}
	ids, err := storeNames(s.releases, maxReleases)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !validID(id) {
			return errors.New("unexpected entry under releases; use a clean fixture")
		}
	}
	sort.Slice(ids, func(i, j int) bool { return older(ids[j], ids[i]) })
	s.Current = ""
	s.Releases = make([]record, 0, len(ids))
	for _, id := range ids {
		r, err := s.inspect(id)
		if err != nil {
			return err
		}
		s.Releases = append(s.Releases, r)
		if current == id && r.Served {
			s.Current = id
		}
	}
	if current != s.Current && !(recovering && s.lookup(current).ID != "") {
		return errors.New("dangling or unconfirmed current release; use a clean fixture")
	}
	receipts, err := storeNames(s.served, maxReleases)
	if err != nil {
		return err
	}
	for _, id := range receipts {
		if !s.lookup(id).Served {
			return errors.New("orphan activation receipt")
		}
	}
	return nil
}

// Reopen the pinned directory to give a repeated inventory scan its
// own stream offset, including a same-process recovery after a failed gate.
func storeNames(dir *os.File, limit int) ([]string, error) {
	f, err := os.OpenFile(child(dir, "."), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return names(f, limit)
}

func (s *store) lookup(id string) record {
	for _, r := range s.Releases {
		if id == r.ID {
			return r
		}
	}
	return record{}
}

// Match ReleaseManager's timestamp, then numeric sequence (not lexical
// -10 before -2), then id. The plan forecasts an id; stage claims its own.
func sequence(id string) int {
	suffix := idRE.FindStringSubmatch(id)[3]
	if suffix == "" {
		return 1
	}
	n, _ := strconv.Atoi(suffix)
	return n
}

func older(a, b string) bool {
	if a[:15] != b[:15] {
		return a[:15] < b[:15]
	}
	if sequence(a) != sequence(b) {
		return sequence(a) < sequence(b)
	}
	return a < b
}

func (s *store) nextID(now time.Time, commit string) (string, error) {
	if len(s.Releases) >= maxReleases {
		return "", errors.New("fixture release limit reached; start a new root")
	}
	stamp := now.UTC().Format(stampFormat)
	tag := "nogit"
	if commit != "" {
		tag = commit[:7]
	}
	id := stamp + "-" + tag
	if len(s.Releases) > 0 && s.Releases[0].ID[:15] == stamp {
		id += "-" + strconv.Itoa(sequence(s.Releases[0].ID)+1)
	}
	if !validID(id) || (len(s.Releases) > 0 && !older(s.Releases[0].ID, id)) {
		return "", errors.New("release clock regressed or sequence exhausted")
	}
	return id, nil
}

func (s *store) verify(ctx context.Context, id string) (artifact, error) {
	r := s.lookup(id)
	if r.ID == "" {
		return artifact{}, errors.New("unknown release id")
	}
	now, err := s.inspect(id)
	if err != nil || now != r {
		return artifact{}, errors.New("release metadata changed")
	}
	dir, err := openChild(s.releases, id, true, true)
	if err != nil {
		return artifact{}, err
	}
	defer dir.Close()
	a, err := scan(ctx, dir, nil, true)
	if err != nil {
		return artifact{}, err
	}
	if a.SHA256 != r.SHA256 {
		return artifact{}, errors.New("artifact does not match its checkpoint")
	}
	return a, nil
}
