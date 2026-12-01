// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

//go:build !darwin && !linux

package vm

import (
	"runtime"
	"syscall"
	"time"
)

// Everywhere else rbgo keeps the two clocks it has always had, read through
// Go's time package, under the ids it has always used; any other number is
// EINVAL, never the wall clock. The BSDs, Solaris and Windows each have their own
// clockid_t table in MRI (FreeBSD: MONOTONIC 4, PROCESS_CPUTIME_ID 15, …;
// Windows: emulated 0..3) — not wired here because there is no MRI on those
// hosts to measure them against.
const (
	clockRealtime  = 0
	clockMonotonic = 6
)

var platformClockConsts = []clockConst{
	{"CLOCK_REALTIME", clockRealtime},
	{"CLOCK_MONOTONIC", clockMonotonic},
}

const clockIDCType = "long"

// clock() counts in CLOCKS_PER_SEC: 1000 on Windows, 1000000 on POSIX.
var clockClocksPerSecRes = func() time.Duration {
	if runtime.GOOS == "windows" {
		return time.Millisecond
	}
	return time.Microsecond
}()

// times(3) and getrusage(2) exist on the POSIX hosts, not on Windows, Plan 9
// or WebAssembly.
var clockHasPosixEmulations = runtime.GOOS != "windows" && runtime.GOOS != "plan9" && runtime.GOARCH != "wasm"

// clockIDNarrow keeps the whole long: no clockid_t is consulted here.
func clockIDNarrow(x int64) int64 { return x }

func platformSymbolicClock(string) (symClock, bool) { return symClock{}, false }

func platformClockGettime(int64) (time.Duration, error) { return 0, syscall.EINVAL }

func platformClockGetres(id int64) (time.Duration, error) {
	if id == clockRealtime || id == clockMonotonic {
		return time.Microsecond, nil
	}
	return 0, syscall.EINVAL
}
