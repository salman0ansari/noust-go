// SPDX-License-Identifier: AGPL-3.0-or-later

package sessionstore

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

// Synthetic token material never enters the storage API.
func synthetic(t *testing.T) [32]byte {
	t.Helper()
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(buf[:])
}

func directoryFor(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func newImage(t *testing.T) (string, [32]byte, Revision) {
	t.Helper()
	root, scope := directoryFor(t), synthetic(t)
	rev, err := Create(root, scope, 10)
	if err != nil {
		t.Fatal(err)
	}
	return root, scope, rev
}

func TestV1Codec(t *testing.T) {
	initial := Image{Scope: synthetic(t), LastNS: 9, Serial: 2, Families: []Family{{1, 4, 5, [][32]byte{synthetic(t), synthetic(t)}}}}
	data, err := encode(initial, 17)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decode(data, 17)
	if err != nil || !reflect.DeepEqual(initial, got) {
		t.Fatal("bad v1 round trip")
	}
	if _, err = decode(data, 16); err == nil {
		t.Fatal("accepted wrong sequence")
	}
	for i := 0; i < len(data); i++ {
		if _, err = decode(data[:i], 17); err == nil {
			t.Fatal("accepted truncated state")
		}
	}
	if _, err = decode(append(data, 0), 17); err == nil {
		t.Fatal("accepted trailing bytes")
	}
	start := binary.Size(header{})
	key := start + binary.Size(row{})
	for name, change := range map[string]func([]byte){
		"magic":             func(b []byte) { b[0] = 0 },
		"old schema":        func(b []byte) { binary.BigEndian.PutUint16(b[4:], 0) },
		"unknown schema":    func(b []byte) { binary.BigEndian.PutUint16(b[4:], version+1) },
		"oversized count":   func(b []byte) { binary.BigEndian.PutUint16(b[start-2:], maxFamilies+1) },
		"backwards time":    func(b []byte) { binary.BigEndian.PutUint64(b[start:], 8) },
		"empty lineage":     func(b []byte) { b[key-1] = 0 },
		"oversized lineage": func(b []byte) { b[key-1] = maxKeys + 1 },
		"duplicate key":     func(b []byte) { copy(b[key+32:], b[key:key+32]) },
		"zero key":          func(b []byte) { clear(b[key : key+32]) },
	} {
		t.Run(name, func(t *testing.T) {
			corrupted := bytes.Clone(data)
			change(corrupted)
			if _, err := decode(corrupted, 17); err == nil {
				t.Fatal("accepted invalid metadata")
			}
		})
	}
}

func TestPrivateFilesAndCopies(t *testing.T) {
	root, scope, rev := newImage(t)
	path := filepath.Join(root, current)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Create(root, scope, 10); err == nil {
		t.Fatal("overwrote live state")
	}
	if _, err := Read(root, rev, synthetic(t)); err == nil {
		t.Fatal("wrong binding")
	}
	if _, err := Read(root, Revision{}, scope); err == nil {
		t.Fatal("untrusted first use")
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, rev, scope); err == nil {
		t.Fatal("group-readable file")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0750); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, rev, scope); err == nil {
		t.Fatal("group-readable directory")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(directoryFor(t), "link")
	if err := os.Symlink(root, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(linked, rev, scope); err == nil {
		t.Fatal("symlink root")
	}
	alternate := directoryFor(t)
	if err := os.WriteFile(filepath.Join(alternate, current), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(alternate, rev, scope); err == nil {
		t.Fatal("transplanted metadata")
	}
	replacement := filepath.Join(root, "replacement")
	if err := os.WriteFile(replacement, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, rev, scope); err == nil {
		t.Fatal("byte-identical file swap")
	}
	root, scope, rev = newImage(t)
	if err := os.Link(filepath.Join(root, current), filepath.Join(directoryFor(t), "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root, rev, scope); err == nil {
		t.Fatal("hard-linked file")
	}
}

func TestInterruptedRevocation(t *testing.T) {
	root, scope, rev := newImage(t)
	key := synthetic(t)
	active, err := Update(root, rev, scope, func(x *Image) error {
		x.Serial++
		x.Families = []Family{{10, 10, 10, [][32]byte{key}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Update(root, active, scope, func(x *Image) error {
		x.Families = nil
		return errors.New("simulated interruption after durable intent")
	})
	if err == nil {
		t.Fatal("acknowledged interrupted operation")
	}
	if _, err = Read(root, active, scope); err == nil {
		t.Fatal("fell back to pre-revocation state")
	}
	if _, err = Create(root, scope, 20); err == nil {
		t.Fatal("reset damaged store")
	}
}

func TestCompareAndSwap(t *testing.T) {
	root, scope, rev := newImage(t)
	var called atomic.Int32
	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := Update(root, rev, scope, func(x *Image) error {
				called.Add(1)
				x.LastNS++
				return nil
			}); err == nil {
				wins.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if called.Load() != 1 || wins.Load() != 1 {
		t.Fatal("concurrent writers committed the same revision")
	}
	if _, err := Read(root, rev, scope); err == nil {
		t.Fatal("stale checkpoint accepted")
	}
}

func TestCASRechecksFileAfterTransition(t *testing.T) {
	root, scope, rev := newImage(t)
	_, err := Update(root, rev, scope, func(x *Image) error {
		path := filepath.Join(root, current)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(root, "swap")
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if err == nil {
		t.Fatal("published over replaced metadata")
	}
	if _, err := Read(root, rev, scope); err == nil {
		t.Fatal("accepted uncertain state")
	}
}
