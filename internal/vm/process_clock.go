// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"math"
	"time"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// Process.clock_gettime and Process.clock_getres, after process.c v4.0.10:
// rb_clock_gettime, rb_clock_getres, make_clock_result and clock_failed (#705).
//
// A clock is either a Symbol naming one of MRI's documented emulations, or a
// number converted with NUM2CLOCKID and handed to the host's clock_gettime(2).
// Before #705 every number that was not CLOCK_MONOTONIC answered the WALL clock,
// so a program asking for a clock rbgo did not have got a plausible wrong value
// instead of MRI's Errno::EINVAL; and the four CPU/raw clock constants were
// missing. The platform half (which constants exist, the syscall, the
// resolutions) lives in process_clock_<goos>.go.

// clockTick is one times(3) tick: 1/CLK_TCK, and CLK_TCK is 100 on Linux and
// Darwin. MRI's TIMES_BASED clocks count in it and report it as their
// resolution (measured on MRI 4.0.10 darwin: 10000000 ns).
const clockTick = 10 * time.Millisecond

// clockRealtimeNow and clockMonotonicNow read the two clocks Time.now and
// Benchmark rely on through the processMonoNow seam, so tests stay
// deterministic. CLOCK_MONOTONIC counts from the first reading in this process
// rather than from boot: only differences between readings are meaningful, the
// same contract MRI documents.
func clockRealtimeNow() time.Duration  { return time.Duration(processMonoNow().UnixNano()) }
func clockMonotonicNow() time.Duration { return processMonoNow().Sub(processClockEpoch) }

// clockProcessCPU is the process's user + system CPU time, getrusage(RUSAGE_SELF)
// at microsecond precision — the source of every *_CLOCK_PROCESS_CPUTIME_ID
// emulation.
func clockProcessCPU() time.Duration {
	u, s := procRusage()
	return time.Duration(math.Round((u+s)*1e6)) * time.Microsecond
}

// symClock is one of MRI's symbolic clocks: how to read it and the resolution
// rb_clock_getres reports for it.
type symClock struct {
	read func() time.Duration
	res  time.Duration
}

// symbolicClock resolves a Symbol clock id the way rb_clock_gettime's chain of
// `if (clk_id == RUBY_..._CLOCK_...)` does, each emulation present only where
// its #ifdef guard holds on the platform rbgo was built for.
func symbolicClock(name string) (symClock, bool) {
	switch name {
	case "GETTIMEOFDAY_BASED_CLOCK_REALTIME": // #ifdef HAVE_GETTIMEOFDAY: everywhere
		return symClock{func() time.Duration { return clockRealtimeNow().Truncate(time.Microsecond) }, time.Microsecond}, true
	case "TIME_BASED_CLOCK_REALTIME": // no guard
		return symClock{func() time.Duration { return clockRealtimeNow().Truncate(time.Second) }, time.Second}, true
	case "CLOCK_BASED_CLOCK_PROCESS_CPUTIME_ID": // no guard; clock() / CLOCKS_PER_SEC
		return symClock{func() time.Duration { return clockProcessCPU().Truncate(clockClocksPerSecRes) }, clockClocksPerSecRes}, true
	}
	if clockHasPosixEmulations {
		switch name {
		case "TIMES_BASED_CLOCK_MONOTONIC": // #ifdef HAVE_TIMES
			return symClock{func() time.Duration { return clockMonotonicNow().Truncate(clockTick) }, clockTick}, true
		case "GETRUSAGE_BASED_CLOCK_PROCESS_CPUTIME_ID": // #ifdef RUSAGE_SELF
			return symClock{clockProcessCPU, time.Microsecond}, true
		case "TIMES_BASED_CLOCK_PROCESS_CPUTIME_ID": // #ifdef HAVE_TIMES
			return symClock{func() time.Duration { return clockProcessCPU().Truncate(clockTick) }, clockTick}, true
		}
	}
	return platformSymbolicClock(name) // MACH_ABSOLUTE_TIME_BASED_CLOCK_MONOTONIC, #ifdef __APPLE__
}

// clockFailed is process.c clock_failed: Errno::EINVAL whose message names the
// call and the clock id as #inspect renders it — `clock_gettime(:foo)`,
// `clock_gettime(1.5)` — so the id the program passed is the one it reads back.
func (vm *VM) clockFailed(name string, clk object.Value) {
	raise("Errno::EINVAL", "Invalid argument - clock_%s(%s)", name, vm.inspectStr(clk))
}

// clockIDArg is NUM2CLOCKID: an Integer passes, a Float is truncated (so 1.5 is
// clock 1, and its EINVAL still names 1.5) after rb_num2long's range check, a
// Bignum is a RangeError naming the C type clockid_t converts through, and
// anything else must answer #to_int with an Integer (rb_to_int). The result is
// then narrowed to clockid_t by clockIDNarrow, which raises the platform's
// "too big / too small to convert" RangeError — MRI 4.0.10 darwin:
// clock_gettime(2**40) is "integer 1099511627776 too big to convert to
// 'unsigned int'", never EINVAL.
func (vm *VM) clockIDArg(v object.Value) int64 {
	switch n := v.(type) {
	case object.Integer:
		return clockIDNarrow(int64(n))
	case object.Float:
		return clockIDNarrow(floatToLong(float64(n)))
	case *object.Bignum:
		raise("RangeError", "bignum too big to convert into '%s'", clockIDCType)
	}
	if object.IsNil(v) || !vm.respondsToDynamic(v, "to_int") {
		raise("TypeError", "no implicit conversion of %s into Integer", classNameOf(v))
	}
	r := vm.send(v, "to_int", nil, nil)
	switch r.(type) {
	case object.Integer, *object.Bignum:
		return vm.clockIDArg(r)
	}
	raise("TypeError", "can't convert %s to Integer (%s#to_int gives %s)", classNameOf(v), classNameOf(v), classNameOf(r))
	return 0
}

// clockArgs checks rb_check_arity(argc, 1, 2) and splits off the unit.
func clockArgs(args []object.Value) (clk, unit object.Value) {
	if len(args) < 1 || len(args) > 2 {
		raise("ArgumentError", "%s", argcMessage(len(args), 1, 2))
	}
	if len(args) == 2 {
		unit = args[1]
	}
	return args[0], unit
}

// clockGettime is rb_clock_gettime.
func (vm *VM) clockGettime(args []object.Value) object.Value {
	clk, unit := clockArgs(args)
	if sym, ok := clk.(object.Symbol); ok {
		c, found := symbolicClock(string(sym))
		if !found {
			vm.clockFailed("gettime", clk)
		}
		return vm.clockResult(c.read(), unit, false)
	}
	switch id := vm.clockIDArg(clk); id {
	case clockRealtime:
		return vm.clockResult(clockRealtimeNow(), unit, false)
	case clockMonotonic:
		return vm.clockResult(clockMonotonicNow(), unit, false)
	default:
		d, err := platformClockGettime(id)
		if err != nil {
			vm.clockFailed("gettime", clk)
		}
		return vm.clockResult(d, unit, false)
	}
}

// clockGetres is rb_clock_getres; it also accepts :hertz, the reciprocal.
func (vm *VM) clockGetres(args []object.Value) object.Value {
	clk, unit := clockArgs(args)
	if sym, ok := clk.(object.Symbol); ok {
		c, found := symbolicClock(string(sym))
		if !found {
			vm.clockFailed("getres", clk)
		}
		return vm.clockResult(c.res, unit, true)
	}
	d, err := platformClockGetres(vm.clockIDArg(clk))
	if err != nil {
		vm.clockFailed("getres", clk)
	}
	return vm.clockResult(d, unit, true)
}

// clockResult is make_clock_result: nil or :float_second by default, the other
// named units, and ArgumentError "unexpected unit: <unit.to_s>" for anything
// else. :hertz is a clock_getres unit only.
func (vm *VM) clockResult(d time.Duration, unit object.Value, getres bool) object.Value {
	name := "float_second"
	if !object.IsNil(unit) {
		sym, ok := unit.(object.Symbol)
		if !ok {
			raise("ArgumentError", "unexpected unit: %s", vm.objAsString(unit))
		}
		name = string(sym)
	}
	switch name {
	case "float_second":
		return object.Float(d.Seconds())
	case "float_millisecond":
		return object.Float(float64(d.Nanoseconds()) / 1e6)
	case "float_microsecond":
		return object.Float(float64(d.Nanoseconds()) / 1e3)
	case "second":
		return object.IntValue(int64(d / time.Second))
	case "millisecond":
		return object.IntValue(int64(d / time.Millisecond))
	case "microsecond":
		return object.IntValue(int64(d / time.Microsecond))
	case "nanosecond":
		return object.IntValue(d.Nanoseconds())
	case "hertz":
		if getres {
			return object.Float(1e9 / float64(d.Nanoseconds()))
		}
	}
	raise("ArgumentError", "unexpected unit: %s", name)
	return nil
}

// defineClockConsts installs the CLOCK_* constants this platform has, in MRI's
// InitVM_process order, each with the host's own clockid_t value.
func (vm *VM) defineClockConsts(mod *RClass) {
	for _, c := range platformClockConsts {
		mod.consts[c.name] = object.IntValue(c.id)
		vm.consts["Process::"+c.name] = object.IntValue(c.id)
	}
}

// clockConst is one Process::CLOCK_* constant.
type clockConst struct {
	name string
	id   int64
}
