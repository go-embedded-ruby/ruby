// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestProcessClockRefusesUnknownClocks pins the #705 defect: an unknown clock id
// used to answer the WALL clock. MRI 4.0.10 raises Errno::EINVAL naming the id as
// #inspect renders it, for clock_gettime and clock_getres alike.
func TestProcessClockRefusesUnknownClocks(t *testing.T) {
	for _, tc := range []struct{ src, class, msg string }{
		{`Process.clock_gettime(999)`, "Errno::EINVAL", "Invalid argument - clock_gettime(999)"},
		{`Process.clock_getres(999)`, "Errno::EINVAL", "Invalid argument - clock_getres(999)"},
		{`Process.clock_gettime(:foo)`, "Errno::EINVAL", "Invalid argument - clock_gettime(:foo)"},
		{`Process.clock_getres(:foo)`, "Errno::EINVAL", "Invalid argument - clock_getres(:foo)"},
		{`Process.clock_gettime("x")`, "TypeError", "no implicit conversion of String into Integer"},
		{`Process.clock_gettime(nil)`, "TypeError", "no implicit conversion of nil into Integer"},
		{`Process.clock_gettime(2**70)`, "RangeError", "bignum too big to convert into '" + clockIDCType + "'"},
		{`Process.clock_gettime(Process::CLOCK_REALTIME, :foo)`, "ArgumentError", "unexpected unit: foo"},
		{`Process.clock_gettime(Process::CLOCK_REALTIME, "foo")`, "ArgumentError", "unexpected unit: foo"},
		{`Process.clock_gettime(Process::CLOCK_REALTIME, :hertz)`, "ArgumentError", "unexpected unit: hertz"},
		// rb_num2long's Float stage and rb_to_int, as MRI 4.0.10 words them.
		{`Process.clock_gettime(Float::NAN)`, "RangeError", "float NaN out of range of integer"},
		{`Process.clock_gettime(1e30)`, "RangeError", "float 1e+30 out of range of integer"},
		{`Process.clock_gettime(-Float::INFINITY)`, "RangeError", "float -Inf out of range of integer"},
		{"o = Object.new; def o.to_int = \"x\"; Process.clock_gettime(o)", "TypeError", "can't convert Object to Integer (Object#to_int gives String)"},
		{`Process.clock_gettime`, "ArgumentError", "wrong number of arguments (given 0, expected 1..2)"},
		{`Process.clock_gettime(0, :second, 1)`, "ArgumentError", "wrong number of arguments (given 3, expected 1..2)"},
	} {
		class, msg := evalErr(t, tc.src)
		if class != tc.class || msg != tc.msg {
			t.Errorf("%s: got %s/%q want %s/%q", tc.src, class, msg, tc.class, tc.msg)
		}
	}
	// An object answering #to_int with an Integer names that clock.
	if got := eval(t, `o = Object.new; def o.to_int = Process::CLOCK_REALTIME; p Process.clock_gettime(o).class`); got != "Float\n" {
		t.Errorf("#to_int clock: got %q", got)
	}
	// clockid_t's own C type bounds the id before the syscall: unsigned int on
	// Darwin (NUM2UINT, measured on MRI 4.0.10), int on Linux (NUM2INT).
	ctype := map[string]string{"darwin": "unsigned int", "linux": "int"}[runtime.GOOS]
	if ctype == "" {
		return
	}
	for _, tc := range []struct{ src, msg string }{
		{`Process.clock_gettime(2**40)`, "integer 1099511627776 too big to convert to '" + ctype + "'"},
		{`Process.clock_getres(-2**40)`, "integer -1099511627776 too small to convert to '" + ctype + "'"},
	} {
		if class, msg := evalErr(t, tc.src); class != "RangeError" || msg != tc.msg {
			t.Errorf("%s: got %s/%q want RangeError/%q", tc.src, class, msg, tc.msg)
		}
	}
}

// TestProcessClockSymbolic covers MRI's documented emulations: each one reads,
// and clock_getres answers the resolution rb_clock_getres gives it.
func TestProcessClockSymbolic(t *testing.T) {
	cases := []struct{ sym, res string }{
		{"GETTIMEOFDAY_BASED_CLOCK_REALTIME", "1000"},
		{"TIME_BASED_CLOCK_REALTIME", "1000000000"},
		{"CLOCK_BASED_CLOCK_PROCESS_CPUTIME_ID", map[bool]string{true: "1000000", false: "1000"}[runtime.GOOS == "windows"]},
	}
	if clockHasPosixEmulations {
		cases = append(cases,
			struct{ sym, res string }{"GETRUSAGE_BASED_CLOCK_PROCESS_CPUTIME_ID", "1000"},
			struct{ sym, res string }{"TIMES_BASED_CLOCK_PROCESS_CPUTIME_ID", "10000000"},
			struct{ sym, res string }{"TIMES_BASED_CLOCK_MONOTONIC", "10000000"})
	}
	for _, c := range cases {
		got := eval(t, `v = Process.clock_gettime(:`+c.sym+`)
p [v.class, v >= 0, Process.clock_getres(:`+c.sym+`, :nanosecond)]`)
		if want := "[Float, true, " + c.res + "]\n"; got != want {
			t.Errorf("%s: got %q want %q", c.sym, got, want)
		}
	}
	// TIME_BASED is whole seconds; GETTIMEOFDAY_BASED whole microseconds.
	if got := eval(t, `p Process.clock_gettime(:TIME_BASED_CLOCK_REALTIME, :nanosecond) % 1_000_000_000`); got != "0\n" {
		t.Errorf("TIME_BASED_CLOCK_REALTIME carries a fraction: %q", got)
	}
	if got := eval(t, `p Process.clock_gettime(:GETTIMEOFDAY_BASED_CLOCK_REALTIME, :nanosecond) % 1000`); got != "0\n" {
		t.Errorf("GETTIMEOFDAY_BASED_CLOCK_REALTIME carries nanoseconds: %q", got)
	}
	// :hertz is the reciprocal, and only clock_getres takes it.
	if got := eval(t, `p Process.clock_getres(:TIME_BASED_CLOCK_REALTIME, :hertz)`); got != "1.0\n" {
		t.Errorf(":hertz: got %q", got)
	}
	if got := eval(t, `p Process.clock_getres(:GETTIMEOFDAY_BASED_CLOCK_REALTIME, :microsecond)`); got != "1\n" {
		t.Errorf(":microsecond: got %q", got)
	}
	if got := eval(t, `p Process.clock_getres(:TIME_BASED_CLOCK_REALTIME, :millisecond)`); got != "1000\n" {
		t.Errorf(":millisecond: got %q", got)
	}
	if got := eval(t, `p Process.clock_getres(:TIME_BASED_CLOCK_REALTIME, :second)`); got != "1\n" {
		t.Errorf(":second: got %q", got)
	}
}

// TestProcessClockCPU: the CPU clocks exist and advance while the process
// computes — the constants were missing before #705.
func TestProcessClockCPU(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("CLOCK_PROCESS_CPUTIME_ID is wired on Darwin and Linux only")
	}
	got := eval(t, `
c = Process::CLOCK_PROCESS_CPUTIME_ID
t0 = Process.clock_gettime(c)
x = 0
x += 1 until Process.clock_gettime(c) > t0
p [Process::CLOCK_THREAD_CPUTIME_ID.class, Process::CLOCK_MONOTONIC_RAW.class,
   Process.clock_gettime(Process::CLOCK_THREAD_CPUTIME_ID).class,
   Process.clock_gettime(Process::CLOCK_MONOTONIC_RAW, :nanosecond).class]`)
	if got != "[Integer, Integer, Float, Integer]\n" {
		t.Errorf("got %q", got)
	}
}

// TestProcessClockDarwin pins the ids and resolutions measured on MRI 4.0.10
// arm64-darwin, and a Float id truncated to a clock Darwin does not have (1)
// while its error still names 1.5.
func TestProcessClockDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin's own clockid_t values")
	}
	got := eval(t, `p %i[CLOCK_REALTIME CLOCK_MONOTONIC CLOCK_PROCESS_CPUTIME_ID CLOCK_THREAD_CPUTIME_ID
  CLOCK_MONOTONIC_RAW CLOCK_UPTIME_RAW CLOCK_MONOTONIC_RAW_APPROX CLOCK_UPTIME_RAW_APPROX].map { Process.const_get(_1) }
p Process.const_defined?(:CLOCK_UPTIME)
p [0, 6, 12].map { Process.clock_getres(_1, :nanosecond) }
p Process.clock_gettime(:MACH_ABSOLUTE_TIME_BASED_CLOCK_MONOTONIC).class`)
	want := "[0, 6, 12, 16, 4, 8, 5, 9]\nfalse\n[1000, 1000, 1000]\nFloat\n"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if runtime.GOARCH == "arm64" {
		if got := eval(t, `p [4, 5, 8, 9, 16].map { Process.clock_getres(_1, :nanosecond) }, Process.clock_getres(:MACH_ABSOLUTE_TIME_BASED_CLOCK_MONOTONIC, :nanosecond)`); got != "[42, 42, 42, 42, 42]\n41\n" {
			t.Errorf("mach resolutions: got %q", got)
		}
	}
	for _, tc := range []struct{ src, msg string }{
		{`Process.clock_gettime(1.5)`, "Invalid argument - clock_gettime(1.5)"},
		{`Process.clock_gettime(-1)`, "Invalid argument - clock_gettime(-1)"},
		{`Process.clock_getres(-1)`, "Invalid argument - clock_getres(-1)"},
	} {
		if class, msg := evalErr(t, tc.src); class != "Errno::EINVAL" || msg != tc.msg {
			t.Errorf("%s: got %s/%q", tc.src, class, msg)
		}
	}
}

// TestFileTimesFromStat covers the File half of #705: File.atime/.ctime read the
// stat struct (they answered mtime), every stamp keeps its nanoseconds and the
// local zone, File#mtime & co. exist with arity 0, and the singleton methods
// declare arity 1 and name their own C function in ENOENT. All witnessed on MRI
// 4.0.10.
func TestFileTimesFromStat(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	at, mt := time.Unix(1_000_000_000, 123_456_789), time.Unix(1_100_000_000, 987_654_321)
	if err := os.Chtimes(f, at, mt); err != nil {
		t.Fatal(err)
	}
	got := runFS(t, `
f = `+rq(f)+`
p [File.atime(f).nsec, File.mtime(f).nsec, File.atime(f).to_i, File.mtime(f).to_i]
p [File.mtime(f).utc?, File.stat(f).mtime.utc?, File.mtime(f).utc_offset == Time.at(0).utc_offset]
p [File.ctime(f) == File.stat(f).ctime, File.atime(f) == File.stat(f).atime]
io = File.new(f)
p [io.mtime == File.mtime(f), io.atime == File.atime(f), io.ctime == File.ctime(f)]
io.close
begin; io.mtime; rescue IOError => e; p e.message; end
p [File.method(:mtime).arity, File.method(:atime).arity, File.instance_method(:ctime).arity, File.instance_method(:mtime).owner]
%i[mtime atime ctime].each { |m| begin; File.send(m, f + "-none"); rescue Errno::ENOENT => e; p e.message.sub(f, "F"); end }
begin; File.mtime; rescue ArgumentError => e; p e.message; end
`)
	want := "[123456789, 987654321, 1000000000, 1100000000]\n" +
		"[false, false, true]\n" +
		"[true, true]\n" +
		"[true, true, true]\n" +
		"\"closed stream\"\n" +
		"[1, 1, 0, File]\n" +
		"\"No such file or directory @ rb_file_s_mtime - F-none\"\n" +
		"\"No such file or directory @ rb_file_s_atime - F-none\"\n" +
		"\"No such file or directory @ rb_file_s_ctime - F-none\"\n" +
		"\"wrong number of arguments (given 0, expected 1)\"\n"
	if runtime.GOOS == "windows" {
		t.Skip("atime is read from a Filetime on Windows; see TestFileStatAtimeIsNotMtime")
	}
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// File.utime and File.lutime WRITE the nanoseconds too: their carrier was
	// whole seconds, so a stamp set from Ruby read back with nsec 0.
	got = runFS(t, `f = `+rq(f)+`
File.utime(Time.at(1_000_000_000, 5, :nsec), Time.at(1_000_000_001, 7, :nsec), f)
p [File.atime(f).nsec, File.mtime(f).nsec]
File.utime(1.5, 2.25, f)
p [File.atime(f).to_r, File.mtime(f).to_r]
File.utime(3, 4, f)
p [File.atime(f).to_r, File.mtime(f).to_r]
File.lutime(Time.at(9, 11, :nsec), Time.at(10, 13, :nsec), f)
p [File.atime(f).nsec, File.mtime(f).nsec]`)
	if want := "[5, 7]\n[(3/2), (9/4)]\n[(3/1), (4/1)]\n[11, 13]\n"; got != want {
		t.Errorf("utime nanoseconds: got %q want %q", got, want)
	}
}
