//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import "context"

func selectedSite(context.Context, siteRequest) bool { return false }
