// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sessionstore stores bounded native metadata for synthetic
// scopesession runs. It never persists identities, bearer material or roles.
// A trusted, separately retained latest revision is required on every read.
package sessionstore

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

var ErrInvalid = errors.New("unavailable or unverified session metadata")

// Revision is a comparison value, not an authorization credential.
// The caller must track the newest successful revision outside the directory.
type Revision struct {
	Sequence uint64
	SHA256   [32]byte
}

// Image is the complete metadata of one binding. Scope is a commitment
// to the immutable fixture, placement, account, permission and limits.
type Image struct {
	Scope              [32]byte
	LastNS             int64
	Serial, Generation uint64
	Families           []Family
}

// Family stores predecessors in rotation order, current digest last.
// Timestamps are UTC Unix nanoseconds, never process-local monotonic ticks.
type Family struct {
	CreatedNS, IssuedNS, ActiveNS int64
	Keys                          [][32]byte
}

const (
	version     = 1
	maxFamilies = 256
	maxKeys     = 9
	maxBytes    = 96 << 10
)

// Fixed-width big-endian fields only. No dynamic type metadata or implicit
// defaults for unknown versions. The first native version has no predecessor.
type header struct {
	Magic              [4]byte
	Version            uint16
	Sequence           uint64
	Scope              [32]byte
	LastNS             int64
	Serial, Generation uint64
	Count              uint16
}

type row struct {
	CreatedNS, IssuedNS, ActiveNS int64
	Count                         uint8
}

func (x Image) valid() bool {
	if x.Scope == [32]byte{} || x.LastNS <= 0 || x.Serial == math.MaxUint64 || x.Generation == math.MaxUint64 ||
		len(x.Families) > maxFamilies {
		return false
	}
	seen := make(map[[32]byte]bool)
	for i, f := range x.Families {
		if f.CreatedNS <= 0 || f.CreatedNS > f.IssuedNS || f.IssuedNS > x.LastNS ||
			f.CreatedNS > f.ActiveNS || f.ActiveNS > x.LastNS || len(f.Keys) == 0 || len(f.Keys) > maxKeys ||
			(len(f.Keys) == 1) != (f.CreatedNS == f.IssuedNS) ||
			(i > 0 && bytes.Compare(x.Families[i-1].Keys[0][:], f.Keys[0][:]) >= 0) {
			return false
		}
		for _, key := range f.Keys {
			if key == [32]byte{} || seen[key] {
				return false
			}
			seen[key] = true
		}
	}
	return uint64(len(seen)) <= x.Serial
}

func encode(x Image, sequence uint64) ([]byte, error) {
	if sequence == 0 || !x.valid() {
		return nil, ErrInvalid
	}
	h := header{[4]byte{'N', 'S', 'M', 'D'}, version, sequence, x.Scope, x.LastNS, x.Serial, x.Generation, uint16(len(x.Families))}
	buf := new(bytes.Buffer)
	if binary.Write(buf, binary.BigEndian, h) != nil {
		return nil, ErrInvalid
	}
	for _, f := range x.Families {
		r := row{f.CreatedNS, f.IssuedNS, f.ActiveNS, uint8(len(f.Keys))}
		if binary.Write(buf, binary.BigEndian, r) != nil || binary.Write(buf, binary.BigEndian, f.Keys) != nil {
			return nil, ErrInvalid
		}
	}
	return buf.Bytes(), nil
}

func decode(data []byte, sequence uint64) (Image, error) {
	buf := bytes.NewReader(data)
	var h header
	if len(data) > maxBytes || binary.Read(buf, binary.BigEndian, &h) != nil ||
		h.Magic != [4]byte{'N', 'S', 'M', 'D'} || h.Version != version || sequence == 0 ||
		sequence != h.Sequence || h.Count > maxFamilies {
		return Image{}, ErrInvalid
	}
	x := Image{Scope: h.Scope, LastNS: h.LastNS, Serial: h.Serial, Generation: h.Generation}
	for i := 0; i < int(h.Count); i++ {
		var r row
		if binary.Read(buf, binary.BigEndian, &r) != nil || r.Count == 0 || r.Count > maxKeys {
			return Image{}, ErrInvalid
		}
		keys := make([][32]byte, r.Count)
		if binary.Read(buf, binary.BigEndian, keys) != nil {
			return Image{}, ErrInvalid
		}
		x.Families = append(x.Families, Family{r.CreatedNS, r.IssuedNS, r.ActiveNS, keys})
	}
	if buf.Len() != 0 || !x.valid() {
		return Image{}, ErrInvalid
	}
	return x, nil
}
