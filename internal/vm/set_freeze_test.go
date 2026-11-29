// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import "testing"

// TestSetFreeze pins a frozen Set to MRI 4.0.10. set.c keeps the frozen state
// in the object's flag and calls rb_check_frozen at the top of every mutator,
// before looking at the members, so a frozen Set refuses even a call that would
// change nothing (add of a present member, delete? of an absent one, a
// select! that keeps all). rbgo's Set had no frozen state at all: freeze was a
// no-op and frozen? answered false. The expected values are MRI's output.
func TestSetFreeze(t *testing.T) {
	const fe = `FrozenError, "can't modify frozen Set: Set[1, 2]"`
	probe := `def t
  r = yield
  p [:ok, (r.is_a?(Set) ? r.to_a : r)]
rescue => e
  p [e.class, e.message]
end
def f = Set[1, 2].freeze
`
	cases := []struct{ src, want string }{
		{`p [Set[1].freeze.frozen?, Set[1].frozen?]`, "[true, false]"},
		{`t { f.add(3) }`, "[" + fe + "]"},
		{`t { f.add(1) }`, "[" + fe + "]"},
		{`t { f << 3 }`, "[" + fe + "]"},
		{`t { f.add?(1) }`, "[" + fe + "]"},
		{`t { f.delete(9) }`, "[" + fe + "]"},
		{`t { f.delete?(9) }`, "[" + fe + "]"},
		{`t { f.clear }`, "[" + fe + "]"},
		{`t { f.merge([3]) }`, "[" + fe + "]"},
		{`t { f.subtract([1]) }`, "[" + fe + "]"},
		{`t { f.replace([7]) }`, "[" + fe + "]"},
		{`t { f.delete_if { true } }`, "[" + fe + "]"},
		{`t { f.keep_if { true } }`, "[" + fe + "]"},
		{`t { f.select! { true } }`, "[" + fe + "]"},
		{`t { f.reject! { false } }`, "[" + fe + "]"},
		{`t { f.map! { _1 } }`, "[" + fe + "]"},
		{`t { f.reset }`, "[" + fe + "]"},
		{`t { f.compare_by_identity }`, "[" + fe + "]"},
		{`t { f.instance_variable_set(:@a, 1) }`, "[" + fe + "]"},
		// set_i_compare_by_identity returns before the frozen check when the flag
		// is already set.
		{`t { Set[1].compare_by_identity.freeze.compare_by_identity }`, "[:ok, [1]]"},
		// flatten! with no nested Set changes nothing and checks nothing.
		{`t { f.flatten! }`, "[:ok, nil]"},
		// reads still work, and a copy that is not frozen can change.
		{`t { [f.include?(1), f.size, f.map { _1 * 2 }, (f | Set[3]).to_a, f.dup.frozen?] }`, "[:ok, [true, 2, [2, 4], [1, 2, 3], false]]"},
		{`t { f.dup.add(3) }`, "[:ok, [1, 2, 3]]"},
		{`t { a = []; f.each { a << _1 }; a }`, "[:ok, [1, 2]]"},
		// A frozen Set refuses a singleton method (explicitlyFrozen's Set arm).
		// MRI's message prints the receiver after rb_singleton_class has given it
		// a singleton, "#<Class:0x…>[1, 2]", which rbgo's Set#inspect does not
		// reproduce, so only the class is pinned here.
		{`begin; f.define_singleton_method(:g) { 1 }; rescue => e; p e.class; end`, "FrozenError"},
		{`s = f; begin; def s.g = 1; rescue => e; p e.class; end`, "FrozenError"},
	}
	for _, c := range cases {
		if got := runSrc(t, probe+c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}
