// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

//go:build darwin

package vm

import (
	"math"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The clock ids <time.h> defines on Darwin, in InitVM_process order. Measured
// on MRI 4.0.10 arm64-darwin: REALTIME 0, MONOTONIC 6, PROCESS_CPUTIME_ID 12,
// THREAD_CPUTIME_ID 16, MONOTONIC_RAW 4, MONOTONIC_RAW_APPROX 5, UPTIME_RAW 8,
// UPTIME_RAW_APPROX 9; CLOCK_UPTIME is not defined.
const (
	clockRealtime  = unix.CLOCK_REALTIME
	clockMonotonic = unix.CLOCK_MONOTONIC
)

var platformClockConsts = []clockConst{
	{"CLOCK_REALTIME", unix.CLOCK_REALTIME},
	{"CLOCK_MONOTONIC", unix.CLOCK_MONOTONIC},
	{"CLOCK_PROCESS_CPUTIME_ID", unix.CLOCK_PROCESS_CPUTIME_ID},
	{"CLOCK_THREAD_CPUTIME_ID", unix.CLOCK_THREAD_CPUTIME_ID},
	{"CLOCK_MONOTONIC_RAW", unix.CLOCK_MONOTONIC_RAW},
	{"CLOCK_MONOTONIC_RAW_APPROX", unix.CLOCK_MONOTONIC_RAW_APPROX},
	{"CLOCK_UPTIME_RAW", unix.CLOCK_UPTIME_RAW},
	{"CLOCK_UPTIME_RAW_APPROX", unix.CLOCK_UPTIME_RAW_APPROX},
}

// clockid_t is an enum on Darwin and NUM2CLOCKID converts through unsigned
// long: MRI 4.0.10 says "bignum too big to convert into 'unsigned long'".
const clockIDCType = "unsigned long"

// clock() counts in CLOCKS_PER_SEC = 1000000 on Darwin.
const clockClocksPerSecRes = time.Microsecond

const clockHasPosixEmulations = true

// clockMachRes is mach_timebase_info's numer/denom in whole nanoseconds, MRI's
// resolution for MACH_ABSOLUTE_TIME_BASED_CLOCK_MONOTONIC: Apple silicon ticks at
// 24 MHz (125/3 → 41, measured on MRI 4.0.10), Intel at 1/1.
// clockMachResCeil is the same ratio rounded UP, which is what libc's
// clock_getres reports for the mach-backed clocks (42 ns measured).
var clockMachRes, clockMachResCeil = func() (time.Duration, time.Duration) {
	if runtime.GOARCH == "arm64" {
		return 41, 42
	}
	return 1, 1
}()

// clockIDNarrow is NUM2UINT, which is how MRI 4.0.10 darwin converts a
// clockid_t (measured): a value past UINT_MAX is "too big", one below INT_MIN
// "too small", and a negative one inside int wraps — so -1 reaches libc, which
// answers EINVAL.
func clockIDNarrow(x int64) int64 {
	if x > math.MaxUint32 {
		raise("RangeError", "integer %d too big to convert to 'unsigned int'", x)
	}
	if x < math.MinInt32 {
		raise("RangeError", "integer %d too small to convert to 'unsigned int'", x)
	}
	return x
}

// platformSymbolicClock adds Darwin's own emulation, a mach_absolute_time
// reading; it is the monotonic clock rbgo reads everywhere.
func platformSymbolicClock(name string) (symClock, bool) {
	if name == "MACH_ABSOLUTE_TIME_BASED_CLOCK_MONOTONIC" {
		return symClock{clockMonotonicNow, clockMachRes}, true
	}
	return symClock{}, false
}

// platformClockGettime is clock_gettime(2) through libc; the int32 conversion
// is the C one (4294967295 is the same bits as -1), and libc answers EINVAL for
// an id it does not know.
func platformClockGettime(id int64) (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(int32(id), &ts); err != nil {
		return 0, err
	}
	return time.Duration(ts.Nano()), nil
}

// platformClockGetres answers what Darwin's clock_getres(3) does, which x/sys
// does not wrap: 1 µs for the gettimeofday-backed clocks, and the mach
// timebase rounded up (42 ns on Apple silicon) for the raw, uptime and thread
// clocks. Measured on MRI 4.0.10 arm64-darwin for every id below.
func platformClockGetres(id int64) (time.Duration, error) {
	switch id {
	case unix.CLOCK_REALTIME, unix.CLOCK_MONOTONIC, unix.CLOCK_PROCESS_CPUTIME_ID:
		return time.Microsecond, nil
	case unix.CLOCK_MONOTONIC_RAW, unix.CLOCK_MONOTONIC_RAW_APPROX,
		unix.CLOCK_UPTIME_RAW, unix.CLOCK_UPTIME_RAW_APPROX, unix.CLOCK_THREAD_CPUTIME_ID:
		return clockMachResCeil, nil
	}
	return 0, syscall.EINVAL
}
