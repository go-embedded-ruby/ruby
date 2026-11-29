// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package vm

import (
	"time"

	"golang.org/x/sys/unix"
)

// The clock ids glibc's <time.h> defines, in InitVM_process order, each behind
// the same `#ifdef CLOCK_X` MRI uses; the FreeBSD-only (VIRTUAL, PROF, *_FAST,
// *_PRECISE, SECOND, UPTIME) and Darwin-only (*_RAW_APPROX, UPTIME_RAW) ids are
// absent on Linux, so they are absent here too.
const (
	clockRealtime  = unix.CLOCK_REALTIME
	clockMonotonic = unix.CLOCK_MONOTONIC
)

var platformClockConsts = []clockConst{
	{"CLOCK_REALTIME", unix.CLOCK_REALTIME},
	{"CLOCK_MONOTONIC", unix.CLOCK_MONOTONIC},
	{"CLOCK_PROCESS_CPUTIME_ID", unix.CLOCK_PROCESS_CPUTIME_ID},
	{"CLOCK_THREAD_CPUTIME_ID", unix.CLOCK_THREAD_CPUTIME_ID},
	{"CLOCK_REALTIME_COARSE", unix.CLOCK_REALTIME_COARSE},
	{"CLOCK_REALTIME_ALARM", unix.CLOCK_REALTIME_ALARM},
	{"CLOCK_MONOTONIC_RAW", unix.CLOCK_MONOTONIC_RAW},
	{"CLOCK_MONOTONIC_COARSE", unix.CLOCK_MONOTONIC_COARSE},
	{"CLOCK_BOOTTIME", unix.CLOCK_BOOTTIME},
	{"CLOCK_BOOTTIME_ALARM", unix.CLOCK_BOOTTIME_ALARM},
	{"CLOCK_TAI", unix.CLOCK_TAI},
}

// clockid_t is int on Linux, so NUM2CLOCKID is NUM2INT: a Bignum fails in
// rb_num2long ("into 'long'") and a Fixnum past int in rb_num2int.
const clockIDCType = "long"

// clock() counts in CLOCKS_PER_SEC = 1000000 (POSIX XSI).
const clockClocksPerSecRes = time.Microsecond

const clockHasPosixEmulations = true

// clockIDNarrow is NUM2INT: rb_num2int's range check, before the syscall.
func clockIDNarrow(x int64) int64 { return int64(mathInt32(x)) }

// No mach_absolute_time off Apple.
func platformSymbolicClock(string) (symClock, bool) { return symClock{}, false }

func platformClockGettime(id int64) (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGettime(int32(id), &ts); err != nil {
		return 0, err
	}
	return time.Duration(ts.Nano()), nil
}

func platformClockGetres(id int64) (time.Duration, error) {
	var ts unix.Timespec
	if err := unix.ClockGetres(int32(id), &ts); err != nil {
		return 0, err
	}
	return time.Duration(ts.Nano()), nil
}
