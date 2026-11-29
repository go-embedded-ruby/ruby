// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"testing"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// TestSetDupClone pins Set#dup / #clone to MRI 4.0.10 (#866): Set defines no dup
// or clone of its own, only initialize_copy (set.c Init_Set), so the copy goes
// through rb_obj_dup / rb_obj_clone and keeps the subclass, the instance
// variables, the singleton (clone only) and a user initialize_copy hook. The
// expected values are MRI's output for the same programs.
func TestSetDupClone(t *testing.T) {
	cases := []struct{ src, want string }{
		{`sub = Class.new(Set); s = sub.new([1, 2]); s.instance_variable_set(:@tag, 7)
d = s.dup; c = s.clone
p [d.class == sub, d.instance_variable_get(:@tag), d.to_a, c.class == sub, c.instance_variable_get(:@tag), c.to_a]`,
			"[true, 7, [1, 2], true, 7, [1, 2]]"},
		// the copy is independent of the original.
		{`s = Set[1, 2]; d = s.dup; d << 3; p [s.size, d.size]`, "[2, 3]"},
		// compare_by_identity survives both, as set_copy copies the table type.
		{`t = Set[1].compare_by_identity; p [t.dup.compare_by_identity?, t.clone.compare_by_identity?]`, "[true, true]"},
		// clone copies the singleton class, dup does not.
		{`s = Set[1]; def s.hello = :hi
p [(s.clone.hello rescue :none), (s.dup.hello rescue :none)]`, "[:hi, :none]"},
		// a subclass hook runs, and super fills the members.
		{`k = Class.new(Set) { def initialize_copy(o) = (super; @copied = true) }
d = k.new([1]).dup; p [d.instance_variable_get(:@copied), d.to_a]`, "[true, [1]]"},
		// a hook that skips super leaves the copy empty: the members arrive only
		// through Set#initialize_copy.
		{`k = Class.new(Set) { def initialize_copy(o) = nil }; p k.new([1]).dup.to_a`, "[]"},
		{`p Set.private_instance_methods(false).include?(:initialize_copy)`, "true"},
		// set_i_initialize_copy: a self-copy is a no-op returning self ...
		{`s = Set[1, 2]; p [s.send(:initialize_copy, s).equal?(s), s.to_a]`, "[true, [1, 2]]"},
		// ... returned BEFORE the iteration check, so it is allowed inside #each.
		{`s = Set[1, 2]; s.each { s.send(:initialize_copy, s) }; p s.to_a`, "[1, 2]"},
		// ... a replace during an iteration is refused ...
		{`s = Set[1]
begin; s.each { s.send(:initialize_copy, Set[9]) }; rescue => e; p [e.class, e.message]; end`,
			`[RuntimeError, "cannot replace set during iteration"]`},
		// ... a non-Set source fails TypedData_Get_Struct ...
		{`begin; Set[1].send(:initialize_copy, [1]); rescue => e; p [e.class, e.message]; end`,
			`[TypeError, "wrong argument type Array (expected set)"]`},
		// ... and a call replaces the members.
		{`p Set[1].send(:initialize_copy, Set[5, 6]).to_a`, "[5, 6]"},
	}
	for _, c := range cases {
		if got := runSrc(t, c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}

// TestDupCopiesGenericIvars: init_copy runs rb_copy_generic_ivar on every dup and
// clone, so a value whose ivars live in the generic table (Array, String, Hash,
// Set) keeps them, in order, and the copy's table is its own.
func TestDupCopiesGenericIvars(t *testing.T) {
	cases := []struct{ src, want string }{
		{`r = [[1], +"s", {a: 1}, Set[1]].map { |o| o.instance_variable_set(:@x, 1); [o.dup.instance_variable_get(:@x), o.clone.instance_variable_get(:@x)] }
p r`, "[[1, 1], [1, 1], [1, 1], [1, 1]]"},
		{`a = [1]; a.instance_variable_set(:@x, 1); a.instance_variable_set(:@y, 2)
d = a.dup; d.instance_variable_set(:@x, 9); p [a.instance_variable_get(:@x), d.instance_variables]`, "[1, [:@x, :@y]]"},
		{`p [1].dup.instance_variables`, "[]"},
	}
	for _, c := range cases {
		if got := runSrc(t, c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}

// TestCopyGenericIvarsToImmediate: an immediate has no table, so a copy onto one
// is dropped rather than dereferencing a missing entry.
func TestCopyGenericIvarsToImmediate(t *testing.T) {
	src := object.NewArrayFromSlice(nil)
	setIvar(src, "@x", object.IntValue(1))
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("copy onto an immediate must be dropped, got panic: %v", r)
			}
		}()
		copyGenericIvars(src, object.IntValue(7))
	}()
	if got := getIvar(src, "@x"); got != object.IntValue(1) {
		t.Fatalf("source ivar changed: %v", got)
	}
}
