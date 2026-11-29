// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"testing"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// TestSetGoInspect covers Set's Go-level Inspect/ToS, the object.Value face a
// host program (or a Go-side error message) reads without a VM. Ruby's
// Set#inspect goes through reprWith(vm), so nothing in the Ruby suite reaches
// the VM-less path, and the coverage ratchet caught it at 0%. The shapes are
// the ones set_i_inspect prints on MRI 4.0.10: "Set[…]" for Set itself, the
// pre-4.0 "#<Foo: {…}>" for a subclass, and a recursion marker for each.
func TestSetGoInspect(t *testing.T) {
	s := newSet()
	s.add(object.Integer(1))
	s.add(object.NewString("a"))
	s.add(s)
	if got, want := s.Inspect(), `Set[1, "a", Set[...]]`; got != want {
		t.Errorf("Set Inspect = %q, want %q", got, want)
	}
	if s.ToS() != s.Inspect() {
		t.Errorf("Set ToS %q differs from Inspect %q", s.ToS(), s.Inspect())
	}

	sub := newSet()
	sub.cls = newClass("Foo", newClass("Set", nil))
	sub.add(object.Integer(2))
	sub.add(sub)
	if got, want := sub.Inspect(), "#<Foo: {2, #<Foo: {...}>}>"; got != want {
		t.Errorf("subclass Inspect = %q, want %q", got, want)
	}
}
