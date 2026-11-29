// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import "testing"

// TestAnonymousClassInspect pins the naming of an anonymous class's instance to
// MRI 4.0.10: rb_obj_inspect, rb_any_to_s and the FrozenError message all name
// the class through rb_class_name, which renders an anonymous class as its
// "#<Class:0x…>" identity. rbgo read the empty name and printed "#<:0x…>" and
// "can't modify frozen : …". Addresses are masked; the shape is MRI's output.
func TestAnonymousClassInspect(t *testing.T) {
	const pre = `def h(s) = s.gsub(/0x\h+/, "X")
k = Class.new
`
	cases := []struct{ src, want string }{
		{`o = k.new; p [h(o.inspect), h(o.to_s)]`, `["#<#<Class:X>:X>", "#<#<Class:X>:X>"]`},
		{`o = k.new; o.instance_variable_set(:@a, 1); p h(o.inspect)`, `"#<#<Class:X>:X @a=1>"`},
		{`begin; k.new.freeze.instance_variable_set(:@a, 1); rescue => e; p h(e.message); end`,
			`"can't modify frozen #<Class:X>: #<#<Class:X>:X>"`},
		{`p h(Class.new(k).new.inspect)`, `"#<#<Class:X>:X>"`},
		// a named class is unchanged.
		{`class Named; end; p Named.new.inspect.start_with?("#<Named:0x")`, "true"},
	}
	for _, c := range cases {
		if got := runSrc(t, pre+c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}

// TestSetSubclassInspect: set_i_inspect prints the "Set[…]" literal form for Set
// itself only. A subclass instance keeps "#<Foo: {1, 2}>", its recursion marker
// is "#<Foo: {...}>", and the members go through their own #inspect, as
// rb_inspect does. The expected values are MRI 4.0.10's output.
func TestSetSubclassInspect(t *testing.T) {
	const pre = `def h(s) = s.gsub(/0x\h+/, "X")
class Foo < Set; end
`
	cases := []struct{ src, want string }{
		{`p Foo[1, 2]`, "#<Foo: {1, 2}>"},
		{`p Foo.new`, "#<Foo: {}>"},
		{`puts Foo[1].to_s`, "#<Foo: {1}>"},
		{`p Set[Foo[1]]`, "Set[#<Foo: {1}>]"},
		{`p [Foo[2]], {a: Foo[3]}`, "[#<Foo: {2}>]\n{a: #<Foo: {3}>}"},
		{`class Bar < Foo; end; p Bar[3]`, "#<Bar: {3}>"},
		{`r = Foo[1]; r << r; p r`, "#<Foo: {1, #<Foo: {...}>}>"},
		{`p h(Class.new(Set)[1].inspect)`, `"#<#<Class:X>: {1}>"`},
		{`p h(Set[Class.new(Set)[1]].inspect)`, `"Set[#<#<Class:X>: {1}>]"`},
		{`module Outer; class Set < ::Set; end; end; p Outer::Set[1]`, "#<Outer::Set: {1}>"},
		// plain Set keeps the 4.0 literal form, inspect and to_s alike.
		{`s = Set[1]; p [s.inspect, s.to_s]`, `["Set[1]", "Set[1]"]`},
		// a member's own #inspect is used, by p and by #inspect.
		{`q = Object.new; def q.inspect = "Q!"; p Set[q], Foo[q]`, "Set[Q!]\n#<Foo: {Q!}>"},
		// a subclass override of #inspect is honoured by p, nested or not.
		{`class Baz < Set; def inspect = "BAZ"; end; p Baz[1], Set[Baz[1]], [Baz[1]]`, "BAZ\nSet[BAZ]\n[BAZ]"},
	}
	for _, c := range cases {
		if got := runSrc(t, pre+c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}
