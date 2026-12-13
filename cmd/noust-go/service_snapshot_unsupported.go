// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package main

import (
	"errors"

	"github.com/salman0ansari/noust-go/internal/state"
)

func ownedSnapshot() (*state.Store, error) {
	return nil, errors.New("this owner-private report requires Linux")
}
