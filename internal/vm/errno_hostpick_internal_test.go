// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"syscall"
	"testing"
)

// hostErrnoSearchLimit bounds the scans below. On Windows a host code below
// 10000 that rb_w32_map_errno's table does not list becomes EINVAL, and a code
// from 10000 up is kept as it is, so an unclaimed code exists only up there.
const hostErrnoSearchLimit = 1 << 16

// unclaimedHostErrno returns a host error code whose MAPPED errno has no
// Errno::Exxx class, which is what decides the class raised. Testing the raw
// number instead picked 1 on Windows, which is ERROR_INVALID_FUNCTION there and
// maps to EINVAL (go-embedded-ruby/ruby#982's windows lane).
func unclaimedHostErrno(t *testing.T) syscall.Errno {
	t.Helper()
	for n := syscall.Errno(1); n < hostErrnoSearchLimit; n++ {
		if _, ok := errnoClasses[mapHostErrno(int64(n))]; !ok {
			return n
		}
	}
	t.Skipf("every host code below %d maps to an errno with a class", hostErrnoSearchLimit)
	return 0
}

// hostErrnoFor returns the smallest host error code that maps to the errno
// named. That is the code itself on POSIX hosts. On Windows syscall.ENOTDIR is
// 3, ERROR_PATH_NOT_FOUND, which MRI maps to ENOENT; ENOTDIR comes from another
// code (ERROR_DIRECTORY).
func hostErrnoFor(t *testing.T, name string) syscall.Errno {
	t.Helper()
	want, ok := errnoNumbers[name]
	if !ok {
		t.Fatalf("%s has no number on this platform", name)
	}
	for n := syscall.Errno(1); n < hostErrnoSearchLimit; n++ {
		if mapHostErrno(int64(n)) == want {
			return n
		}
	}
	t.Fatalf("no host code below %d maps to %s", hostErrnoSearchLimit, name)
	return 0
}
