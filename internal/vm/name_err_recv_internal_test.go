// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"testing"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// TestNameErrMesgRecvKeepsAGoPanic pins the other half of nameErrMesgRecv's
// recover: a Ruby exception raised by #name or #inspect falls back to
// rb_any_to_s, but a Go panic is an interpreter bug and must reach the caller
// unchanged rather than be turned into a plausible "#<Class:0x…>".
func TestNameErrMesgRecvKeepsAGoPanic(t *testing.T) {
	vm := New(nil)
	c := newClass("Boom", vm.consts["Object"].(*RClass))
	c.smethods["name"] = &Method{name: "name", owner: c, native: func(*VM, object.Value, []object.Value, *Proc) object.Value {
		panic("a Go bug")
	}}
	defer func() {
		if r := recover(); r != "a Go bug" {
			t.Fatalf("recovered %#v, want the Go panic itself", r)
		}
	}()
	s := vm.nameErrMesgRecv(c)
	t.Fatalf("a Go panic was swallowed into %q", s)
}
