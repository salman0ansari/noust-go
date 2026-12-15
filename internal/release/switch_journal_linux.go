// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

const (
	switchJournalName  = ".switch-journal"
	switchDraftName    = ".switch-draft"
	switchLinkName     = ".switch-link"
	switchFallbackName = ".switch-fallback"
	switchReceiptName  = ".switch-receipt"
	switchLimit        = 512
	switchPrepared     = "prepared"
	switchAccepted     = "accepted"
)

type switchFrame struct {
	Phase        string
	Before       string
	BeforeHash   string
	Target       string
	TargetHash   string
	TargetServed bool
	Binding      string `json:",omitempty"`
}

type sealedSwitch struct {
	switchFrame
	Seal string
}

var errJournal = errors.New("static switch journal unavailable or inconsistent")

func (j switchFrame) valid() bool {
	return (j.Phase == switchPrepared || j.Phase == switchAccepted) &&
		((j.Before == "" && j.BeforeHash == "") || (validID(j.Before) && digestRE.MatchString(j.BeforeHash))) &&
		validID(j.Target) && digestRE.MatchString(j.TargetHash) && j.Before != j.Target
}

func (s *store) encodeFrame(j switchFrame) (string, error) {
	if !j.valid() || s.paired != (j.Binding != "") || j.Binding != "" && !digestRE.MatchString(j.Binding) {
		return "", errJournal
	}
	info, err := s.root.Stat()
	if err != nil || !safe(info, true) {
		return "", errJournal
	}
	st := info.Sys().(*syscall.Stat_t)
	mac := hmac.New(sha256.New, s.key)
	fmt.Fprintf(mac, "noust/static-switch/v1\x00%d\x00%d\x00", st.Dev, st.Ino)
	fmt.Fprintf(mac, "%s\x00%s\x00%s\x00%s\x00%s\x00%t",
		j.Phase, j.Before, j.BeforeHash, j.Target, j.TargetHash, j.TargetServed)
	if j.Binding != "" {
		fmt.Fprintf(mac, "\x00paired-v2\x00%s", j.Binding)
	}
	raw, err := json.Marshal(sealedSwitch{j, hex.EncodeToString(mac.Sum(nil))})
	if err != nil || len(raw) > switchLimit {
		return "", errJournal
	}
	return string(raw), nil
}

func (s *store) decodeFrame(raw string) (switchFrame, error) {
	var sealed sealedSwitch
	if len(raw) == 0 || json.Unmarshal([]byte(raw), &sealed) != nil {
		return switchFrame{}, errJournal
	}
	// Comparing with the canonical bytes rejects duplicates, unknown fields,
	// whitespace aliases, partial writes and a transposed/forged seal.
	expect, err := s.encodeFrame(sealed.switchFrame)
	if err != nil || !hmac.Equal([]byte(raw), []byte(expect)) {
		return switchFrame{}, errJournal
	}
	return sealed.switchFrame, nil
}

// Never open symlinks, hard links, directories or files outside this root.
// Empty scratch files are possible after the process dies during an O_EXCL
// write. They are not a journal; callers must not infer an intent from them.
func (s *store) switchFile(name string) (text string, exists bool, err error) {
	f, err := openChild(s.root, name, false, true)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, errJournal
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, switchLimit+1))
	if err != nil || len(raw) > switchLimit {
		return "", false, errJournal
	}
	return string(raw), true, nil
}

func (s *store) switchLink(name string) (id string, err error) {
	file := child(s.root, name)
	fi, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return "", errJournal
	}
	st := fi.Sys().(*syscall.Stat_t)
	raw, err := os.Readlink(file)
	id, ok := strings.CutPrefix(raw, "releases/")
	if err != nil || !ok || !validID(id) || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) {
		return "", errJournal
	}
	return id, nil
}

// persistFrame commits the prepared intent or positive acceptance before
// the next step. A failed write/sync may leave a recoverable earlier state;
// the caller never assumes either state was durably published on error.
func (s *store) persistFrame(j switchFrame) error {
	raw, err := s.encodeFrame(j)
	if err != nil {
		return err
	}
	if err := put(s.root, switchDraftName, raw); err != nil {
		return err
	}
	if err := os.Rename(child(s.root, switchDraftName), child(s.root, switchJournalName)); err != nil {
		return err
	}
	return s.root.Sync()
}

// moveSelection atomically replaces a nonempty link, including rollback.
// Removing the link is permitted only when restoring an originally empty
// store. It never replaces an unexpected selection or follows the link.
func (s *store) moveSelection(expected, next string) error {
	if actual, err := s.current(); err != nil || actual != expected || next == expected {
		return errJournal
	}
	if next == "" {
		if err := os.Remove(child(s.root, "current")); err != nil {
			return err
		}
	} else {
		if !validID(next) {
			return errJournal
		}
		if err := os.Symlink("releases/"+next, child(s.root, switchLinkName)); err != nil {
			return err
		}
		if actual, err := s.current(); err != nil || actual != expected {
			return errJournal
		}
		if err := os.Rename(child(s.root, switchLinkName), child(s.root, "current")); err != nil {
			return err
		}
	}
	return s.root.Sync()
}

// Reserve the fallback inode before exposing a tentative selection. A
// failed gate does not require an allocation on a full filesystem.
func (s *store) reserveFallback(j switchFrame) error {
	if j.Before == "" {
		return nil
	}
	if err := os.Symlink("releases/"+j.Before, child(s.root, switchFallbackName)); err != nil {
		return err
	}
	return s.root.Sync()
}

func (s *store) restoreSelection(j switchFrame) error {
	if j.Before == "" {
		return s.moveSelection(j.Target, "")
	}
	if !s.selectionIs(j.Target) {
		return errJournal
	}
	fallback, err := s.switchLink(switchFallbackName)
	if err != nil || fallback != j.Before {
		return errJournal
	}
	if err := os.Rename(child(s.root, switchFallbackName), child(s.root, "current")); err != nil {
		return err
	}
	return s.root.Sync()
}

func (s *store) discardFallback(j switchFrame) error {
	fallback, err := s.switchLink(switchFallbackName)
	if err != nil || fallback != j.Before {
		return errJournal
	}
	if fallback != "" {
		return os.Remove(child(s.root, switchFallbackName))
	}
	return nil
}

func (s *store) selectionIs(id string) bool {
	selected, err := s.current()
	return err == nil && selected == id
}

func (s *store) durableReceipt(j switchFrame) error {
	if j.Phase != switchAccepted || !s.selectionIs(j.Target) {
		return errJournal
	}
	r, err := s.inspect(j.Target)
	if err != nil || r.SHA256 != j.TargetHash || (j.TargetServed && !r.Served) {
		return errJournal
	}
	if !r.Served {
		if err := put(s.root, switchReceiptName, s.seal("served", j.Target, j.TargetHash)); err != nil {
			return err
		}
		dest := child(s.served, j.Target)
		if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
			return errJournal
		}
		if err := os.Rename(child(s.root, switchReceiptName), dest); err != nil {
			return err
		}
	}
	if err := s.served.Sync(); err != nil {
		return err
	}
	return s.root.Sync()
}

func (s *store) phase(name string) {
	if s.observeSwitch != nil {
		s.observeSwitch(name)
	}
}

type switchScratch struct {
	draft, receipt, fallback bool
	link                     string
}

// Check every journal/selection/receipt combination and any known scratch
// bytes *before* modifying the store. A partial scratch file is recognized
// only as a prefix of the exact next write authorized by a valid journal.
func (s *store) checkSwitch(ctx context.Context, j switchFrame, current string, incomplete bool) (switchScratch, error) {
	var work switchScratch
	target := s.lookup(j.Target)
	if target.ID == "" || target.SHA256 != j.TargetHash || (j.TargetServed && !target.Served) {
		return work, errJournal
	}
	if j.Before != "" {
		prev := s.lookup(j.Before)
		if prev.ID == "" || !prev.Served || prev.SHA256 != j.BeforeHash {
			return work, errJournal
		}
		if _, err := s.verify(ctx, prev.ID); err != nil {
			return work, errJournal
		}
	}
	if _, err := s.verify(ctx, j.Target); err != nil {
		return work, errJournal
	}
	draft, hasDraft, err := s.switchFile(switchDraftName)
	if err != nil {
		return work, err
	}
	receipt, hasReceipt, err := s.switchFile(switchReceiptName)
	if err != nil {
		return work, err
	}
	link, err := s.switchLink(switchLinkName)
	if err != nil {
		return work, err
	}
	fallback, err := s.switchLink(switchFallbackName)
	if err != nil || (fallback != "" && fallback != j.Before) {
		return work, errJournal
	}
	switch {
	case incomplete:
		if current != j.Before || hasReceipt || link != "" || fallback != "" || !hasDraft || target.Served != j.TargetServed {
			return work, errJournal
		}
	case j.Phase == switchPrepared:
		if (current != j.Before && current != j.Target) || hasReceipt || target.Served != j.TargetServed ||
			(link != "" && (current != j.Before || link != j.Target)) ||
			((current == j.Target || link != "") && fallback != j.Before) {
			return work, errJournal
		}
		if hasDraft {
			next := j
			next.Phase = switchAccepted
			expect, err := s.encodeFrame(next)
			if err != nil || !strings.HasPrefix(expect, draft) || current != j.Target || link != "" {
				return work, errJournal
			}
		}
	case j.Phase == switchAccepted:
		if current != j.Target || link != "" || hasDraft ||
			(hasReceipt && (target.Served || !strings.HasPrefix(s.seal("served", j.Target, j.TargetHash), receipt))) {
			return work, errJournal
		}
	default:
		return work, errJournal
	}
	return switchScratch{draft: hasDraft, receipt: hasReceipt, link: link, fallback: fallback != ""}, ctx.Err()
}

func (s *store) removeScratch(w switchScratch) error {
	for _, item := range []struct {
		name   string
		exists bool
	}{
		{switchDraftName, w.draft},
		{switchLinkName, w.link != ""},
		{switchReceiptName, w.receipt},
		{switchFallbackName, w.fallback},
	} {
		if item.exists {
			if err := os.Remove(child(s.root, item.name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *store) finishSwitch() error {
	// Persist scratch cleanup before dropping the authority to recognize
	// it. A surviving journal alone is always safe to try again.
	if err := s.root.Sync(); err != nil {
		return err
	}
	if err := os.Remove(child(s.root, switchJournalName)); err != nil {
		return err
	}
	return s.root.Sync()
}

func (s *store) recoverSwitch(ctx context.Context) (Recovery, error) {
	return s.recoverSwitchWithBinding(ctx, "")
}

func (s *store) recoverSwitchWithBinding(ctx context.Context, binding string) (Recovery, error) {
	diskCurrent, err := s.current()
	if err != nil {
		return Recovery{}, errJournal
	}
	raw, pending, err := s.switchFile(switchJournalName)
	if err != nil {
		return Recovery{}, err
	}
	if !pending {
		raw, pending, err = s.switchFile(switchDraftName)
		if err != nil {
			return Recovery{}, err
		}
		if !pending {
			// An idle store is not permission to clean unknown leftovers.
			_, receipt, err := s.switchFile(switchReceiptName)
			link, linkErr := s.switchLink(switchLinkName)
			fallback, fallbackErr := s.switchLink(switchFallbackName)
			if err != nil || linkErr != nil || fallbackErr != nil || receipt ||
				link != "" || fallback != "" || diskCurrent != s.Current {
				return Recovery{}, errJournal
			}
			if diskCurrent != "" {
				if _, err := s.verify(ctx, diskCurrent); err != nil {
					return Recovery{}, errJournal
				}
			}
			return Recovery{Outcome: "none", Current: diskCurrent}, ctx.Err()
		}
		// Only a fully authenticated prepared draft may be discarded when
		// the intent rename did not happen. Never guess around a torn draft.
		j, err := s.decodeFrame(raw)
		if err != nil || j.Phase != switchPrepared || j.Binding != binding {
			return Recovery{}, errJournal
		}
		w, err := s.checkSwitch(ctx, j, diskCurrent, true)
		if err != nil {
			return Recovery{}, err
		}
		if !s.selectionIs(diskCurrent) {
			return Recovery{}, errJournal
		}
		if err := s.removeScratch(w); err != nil {
			return Recovery{}, err
		}
		if err := s.root.Sync(); err != nil {
			return Recovery{}, err
		}
		return Recovery{Outcome: "none", Current: diskCurrent}, nil
	}

	j, err := s.decodeFrame(raw)
	if err != nil || j.Binding != binding {
		return Recovery{}, errJournal
	}
	w, err := s.checkSwitch(ctx, j, diskCurrent, false)
	if err != nil {
		return Recovery{}, err
	}
	if !s.selectionIs(diskCurrent) {
		return Recovery{}, errJournal
	}
	if j.Phase == switchPrepared && diskCurrent == j.Target {
		w.fallback = false // Needed for the allocation-free restore.
	}
	if err := s.removeScratch(w); err != nil {
		return Recovery{}, err
	}
	if j.Phase == switchPrepared {
		if diskCurrent != j.Before {
			if err := s.restoreSelection(j); err != nil {
				return Recovery{}, err
			}
		}
		if binding == "" {
			if err := s.finishSwitch(); err != nil {
				return Recovery{}, err
			}
		} else if err := s.root.Sync(); err != nil {
			return Recovery{}, err
		}
		return Recovery{Outcome: "restored", Current: j.Before}, nil
	}
	if err := s.durableReceipt(j); err != nil {
		return Recovery{}, err
	}
	if binding == "" {
		if err := s.finishSwitch(); err != nil {
			return Recovery{}, err
		}
	}
	return Recovery{Outcome: "completed", Current: j.Target}, nil
}
