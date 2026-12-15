// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"syscall"

	"github.com/salman0ansari/noust-go/internal/protectedpath"
)

const (
	buildHandoffChild = "release"
	buildHandoffKey   = "NSHR1 "
)

// BuildStagePin identifies one exact unserved fixture inside its local
// store. It carries no switch authority or store key.
type BuildStagePin struct {
	ID, WorkspaceSHA256 string
}

// StageBuildHandoff stages a copy from an already verified private payload
// descriptor under a NEW disposable child. Its distinct marker makes all
// ordinary and paired entry points refuse it. This interface provides no
// way to open the workspace for serving, selection, rollback or recovery.
func StageBuildHandoff(ctx context.Context, parent, payload *os.File, tree, index string) (BuildStagePin, error) {
	if ctx == nil || ctx.Err() != nil || !digestRE.MatchString(tree) || !digestRE.MatchString(index) || payload == nil {
		return BuildStagePin{}, ErrPin
	}
	if _, err := protectedpath.CaptureParent(parent); err != nil {
		return BuildStagePin{}, ErrWorkspace
	}
	if children, err := storeNames(parent, 0); err != nil || len(children) != 0 {
		return BuildStagePin{}, ErrWorkspace
	}
	src, err := openChild(payload, ".", true, true)
	if err != nil {
		return BuildStagePin{}, ErrPin
	}
	defer src.Close()
	if err := initRootAt(parent, buildHandoffChild, marker, buildHandoffKey); err != nil {
		return BuildStagePin{}, ErrWorkspace
	}
	s, err := buildHandoffStore(parent)
	if err != nil {
		return BuildStagePin{}, err
	}
	defer s.close()
	if s.Current != "" || len(s.Releases) != 0 {
		return BuildStagePin{}, ErrWorkspace
	}
	staged, err := s.prepareFrom(ctx, request{op: "stage", digest: tree}, src)
	if err != nil || !staged.Changed || !validID(staged.ID) {
		return BuildStagePin{}, ErrPin
	}
	if s.load(false) != nil || !s.isBuildStage(ctx, staged.ID, tree, index) {
		return BuildStagePin{}, ErrSelection
	}
	return s.buildStagePin(staged.ID, tree, index)
}

// VerifyBuildHandoff checks a single previously staged, never-served sample
// under the held disposable parent. It cannot modify or re-admit the stage.
func VerifyBuildHandoff(ctx context.Context, parent *os.File, pin BuildStagePin, tree, index string) error {
	if ctx == nil || ctx.Err() != nil || !ValidCheckPins(pin.ID, tree, index) ||
		!digestRE.MatchString(pin.WorkspaceSHA256) {
		return ErrPin
	}
	if _, err := protectedpath.CaptureParent(parent); err != nil {
		return ErrWorkspace
	}
	s, err := buildHandoffStore(parent)
	if err != nil {
		return err
	}
	defer s.close()
	actual, err := s.buildStagePin(pin.ID, tree, index)
	if err != nil || !hmac.Equal([]byte(actual.WorkspaceSHA256), []byte(pin.WorkspaceSHA256)) ||
		!s.isBuildStage(ctx, pin.ID, tree, index) {
		return ErrSelection
	}
	return nil
}

func (s *store) buildStagePin(id, tree, index string) (BuildStagePin, error) {
	i, err := s.root.Stat()
	if err != nil || !safe(i, true) {
		return BuildStagePin{}, ErrWorkspace
	}
	meta := i.Sys().(*syscall.Stat_t)
	m := hmac.New(sha256.New, s.key)
	fmt.Fprintf(m, "noust/build-stage/v1\x00%d:%d:%d\x00%s\x00%s\x00%s",
		meta.Uid, meta.Dev, meta.Ino, id, tree, index)
	return BuildStagePin{ID: id, WorkspaceSHA256: hex.EncodeToString(m.Sum(nil))}, nil
}

func buildHandoffStore(parent *os.File) (*store, error) {
	root, err := openChild(parent, buildHandoffChild, true, true)
	if err != nil {
		return nil, ErrWorkspace
	}
	s, err := openStoreRoot(root, false, buildHandoffKey)
	if err != nil {
		return nil, ErrWorkspace
	}
	if err := s.load(false); err != nil {
		s.close()
		return nil, ErrWorkspace
	}
	return s, nil
}

func (s *store) isBuildStage(ctx context.Context, id, tree, index string) bool {
	if s.Current != "" || len(s.Releases) != 1 || s.Releases[0] != (record{ID: id, SHA256: tree}) {
		return false
	}
	current, err := s.current()
	return err == nil && current == "" && s.stageBytesMatch(ctx, id, tree, index)
}
