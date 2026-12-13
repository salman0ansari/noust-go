//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import "context"

func checkDelivery(context.Context, releaseCheckRequest) (releaseCheckReceipt, bool) {
	return releaseCheckReceipt{}, false
}
