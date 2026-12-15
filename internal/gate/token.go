// SPDX-License-Identifier: AGPL-3.0-or-later

// Package gate authenticates the separate, local snapshot viewer. It never
// reads Python's production credentials, accounts, keys or session storage.
package gate

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

type digest = [sha256.Size]byte

var errTokenFile = errors.New("use an absolute, owner-only (0400 or 0600), regular --token-file containing a freshly generated viewer token")

// GenerateToken does not print, persist or rotate any secret. Only the explicit
// CLI command outputs a token, so server logs never contain a working credential.
func GenerateToken() (string, error) {
	token, err := randomValue()
	if err != nil {
		return "", err
	}
	return "noust_" + token, nil
}

func randomValue() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// readToken reads a dedicated synthetic/viewer credential, not Python's
// web-token hash. Opening each time ensures a rotation invalidates old sessions.
// Linux O_NOFOLLOW and a descriptor check avoid reading through a final symlink
// or blocking on a FIFO. All ancestors must be real, trusted directories.
func readToken(path string) (digest, error) {
	var empty digest
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return empty, errTokenFile
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return empty, errTokenFile
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return empty, errTokenFile
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || (info.Mode().Perm() != 0400 && info.Mode().Perm() != 0600) {
		return empty, errTokenFile
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return empty, errTokenFile
	}
	// One byte beyond the maximum accepted length detects truncation.
	// The file is deliberately re-read on every request, never cached.
	var buf [67]byte
	defer clear(buf[:])
	n, err := io.ReadFull(f, buf[:])
	if n == len(buf) || err != io.ErrUnexpectedEOF {
		return empty, errTokenFile
	}
	token := bytes.TrimSuffix(bytes.TrimSuffix(buf[:n], []byte("\n")), []byte("\r"))
	// Reject bare hex digests (including Python's web-token) and web-secret.
	if len(token) != 49 || !bytes.HasPrefix(token, []byte("noust_")) {
		return empty, errTokenFile
	}
	var raw [32]byte
	n, err = base64.RawURLEncoding.Strict().Decode(raw[:], token[6:])
	if err != nil || n != len(raw) {
		return empty, errTokenFile
	}
	return sha256.Sum256(token), nil
}
