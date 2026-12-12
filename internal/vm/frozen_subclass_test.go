// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm_test

import "testing"

// Every expected value below was verified byte-for-byte against MRI Ruby 4.0.10
// through scripts/conformance/rubyspec/cmd/oracle.
//
// An instance of a String, Array, Hash or Range subclass wraps a builtin value.
// MRI keeps one object and one frozen flag, so freezing the instance must
// refuse every mutator, the FrozenError must name the subclass, and #dup /
// #clone must carry the wrapped value (a copy that lost it used to crash on its
// first mutator and lost a Range's bounds).

const frozenSubclassPrelude = `
class S < String; end
class A < Array; end
class H < Hash; end
class R < Range; end
C = Class.new(Range)
def t
  p yield
rescue => e
  p [e.class, e.message]
end
s = S.new("ab").freeze
a = A.new([1]).freeze
h = H.new.freeze
r = R.new(1, 2).freeze
`

func TestFrozenSubclassInstances(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"s_frozen", `t { [s.frozen?, s.class] }`, "[true, S]\n"},
		{"s_mut", `t { s << "c" }`, "[FrozenError, \"can't modify frozen S: \\\"ab\\\"\"]\n"},
		{"s_upcase_bang", `t { s.upcase! }`, "[FrozenError, \"can't modify frozen S: \\\"ab\\\"\"]\n"},
		{"s_nonmut", `t { [s.upcase, s.size, s + "z"] }`, "[\"AB\", 2, \"abz\"]\n"},
		{"s_dup", `t { d = s.dup; [d.frozen?, d.class, (d << "c"), d] }`, "[false, S, \"abc\", \"abc\"]\n"},
		{"s_clone", `t { c = s.clone; [c.frozen?, c.class] }`, "[true, S]\n"},
		{"s_clone_mut", `t { s.clone << "c" }`, "[FrozenError, \"can't modify frozen S: \\\"ab\\\"\"]\n"},
		{"s_clone_nf", `t { c = s.clone(freeze: false); [c.frozen?, (c << "d"), s] }`, "[false, \"abd\", \"ab\"]\n"},
		{"s_ivar", `t { s.instance_variable_set(:@x, 1) }`, "[FrozenError, \"can't modify frozen S: \\\"ab\\\"\"]\n"},
		{"a_mut", `t { a << 2 }`, "[FrozenError, \"can't modify frozen A: [1]\"]\n"},
		{"a_push", `t { a.push(3) }`, "[FrozenError, \"can't modify frozen A: [1]\"]\n"},
		{"a_nonmut", `t { [a.map { _1 * 2 }, a.size] }`, "[[2], 1]\n"},
		{"a_dup", `t { d = a.dup; [d.frozen?, d.class, (d << 2)] }`, "[false, A, [1, 2]]\n"},
		{"a_clone_nf", `t { c = a.clone(freeze: false); [c.frozen?, (c << 9), a] }`, "[false, [1, 9], [1]]\n"},
		{"h_mut", `t { h[:k] = 1 }`, "[FrozenError, \"can't modify frozen H: {}\"]\n"},
		{"h_store", `t { h.store(:k, 1) }`, "[FrozenError, \"can't modify frozen H: {}\"]\n"},
		{"h_dup", `t { d = h.dup; d[:k] = 1; [d.frozen?, d] }`, "[false, {k: 1}]\n"},
		{"r_init", `t { r.send(:initialize, 3, 4) }`, "[FrozenError, \"can't modify frozen R: 1..2\"]\n"},
		{"r_class_new_init", `t { x = C.new(1, 2); x.freeze; x.send(:initialize, 1, 2) }`, "[FrozenError, \"can't modify frozen C: 1..2\"]\n"},
		{"r_dup", `t { d = r.dup; [d.frozen?, d.class, d] }`, "[false, R, 1..2]\n"},
		{"r_dup_init", `t { r.dup.send(:initialize, 3, 4) }`, "[NameError, \"'initialize' called twice\"]\n"},
		{"r_nonmut", `t { [r.to_a, r.include?(2)] }`, "[[1, 2], true]\n"},
		{"marshal_freeze_frozen", `t { [S.new("ab"), A.new([1]), H.new, R.new(1, 2), [1], {}].map { Marshal.load(Marshal.dump(_1), freeze: true).frozen? } }`, "[true, true, true, true, true, true]\n"},
		{"marshal_freeze_s", `t { Marshal.load(Marshal.dump(S.new("ab")), freeze: true) << "c" }`, "[FrozenError, \"can't modify frozen S: \\\"ab\\\"\"]\n"},
		{"marshal_freeze_a", `t { Marshal.load(Marshal.dump(A.new([1])), freeze: true) << 2 }`, "[FrozenError, \"can't modify frozen A: [1]\"]\n"},
		{"marshal_freeze_h", `t { Marshal.load(Marshal.dump(H.new), freeze: true)[:k] = 1 }`, "[FrozenError, \"can't modify frozen H: {}\"]\n"},
		{"marshal_freeze_r", `t { Marshal.load(Marshal.dump(R.new(1, 2)), freeze: true).send(:initialize, 3, 4) }`, "[FrozenError, \"can't modify frozen R: 1..2\"]\n"},
		{"marshal_freeze_array", `t { Marshal.load(Marshal.dump([1]), freeze: true) << 2 }`, "[FrozenError, \"can't modify frozen Array: [1]\"]\n"},
		{"marshal_freeze_hash", `t { Marshal.load(Marshal.dump({}), freeze: true)[:k] = 1 }`, "[FrozenError, \"can't modify frozen Hash: {}\"]\n"},
		{"unfrozen_s", `t { x = S.new("q"); x << "r"; [x.frozen?, x] }`, "[false, \"qr\"]\n"},
		{"unfrozen_a", `t { x = A.new; x << 1; [x.frozen?, x] }`, "[false, [1]]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := frozenSubclassPrelude + tc.src
			if got := eval(t, src); got != tc.want {
				t.Errorf("src=%q\n got=%q\nwant=%q", tc.src, got, tc.want)
			}
		})
	}
}
