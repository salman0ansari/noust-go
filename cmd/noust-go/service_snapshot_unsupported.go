// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package main

import (
	"errors"

	"github.com/salman0ansari/noust-go/internal/state"
)

func serviceSnapshot() (*state.Store, error) {
	return nil, errors.New("recorded service inventory requires Linux")
}
