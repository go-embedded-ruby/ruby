// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"io"
	"testing"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// reportWithSink runs reportThreadException for a thread that died of a
// RuntimeError, with $stderr set to an object whose #write is write.
func reportWithSink(t *testing.T, write func()) {
	t.Helper()
	vm := New(io.Discard)
	cls := newClass("ReportSink", vm.cObject)
	cls.define("write", func(_ *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		write()
		return object.NilV
	})
	vm.globals["$stderr"] = &RObject{class: cls, ivars: map[string]object.Value{}}
	exc := vm.send(vm.consts["RuntimeError"], "new", []object.Value{object.NewString("x")}, nil)
	th := &RThread{err: &RubyError{Class: "RuntimeError", Obj: exc}, reportOnException: true}
	vm.reportThreadException(th)
}

// TestReportThreadExceptionSwallowsARubyError: a $stderr whose #write raises
// must not turn the report into a second failure, as rb_ec_error_print runs
// under EC_PUSH_TAG. (MRI 4.0.10 itself never returns from this case: the
// probe hangs for 30 s, so the behaviour asserted here is rbgo's, not a copy.)
func TestReportThreadExceptionSwallowsARubyError(t *testing.T) {
	calls := 0
	reportWithSink(t, func() {
		calls++
		raise("RuntimeError", "boom")
	})
	if calls != 1 {
		t.Errorf("the report must stop at the first failing write, wrote %d times", calls)
	}
}

// TestReportThreadExceptionKeepsAGoPanic: a Go-level panic while printing is
// an rbgo defect, not a Ruby exception, and must not be swallowed.
func TestReportThreadExceptionKeepsAGoPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != "plain go panic" {
			t.Errorf("a Go panic while reporting must propagate, got %v", r)
		}
	}()
	reportWithSink(t, func() { panic("plain go panic") })
	t.Fatal("expected the Go panic to propagate")
}
