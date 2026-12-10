// SPDX-License-Identifier: Apache-2.0
// Build-tag helper identifying whether the Go race detector is disabled.
//go:build !race

package daemon_test

func isRaceEnabled() bool { return false }
