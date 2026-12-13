// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm_test

import "testing"

// Every expected value below was verified byte-for-byte against MRI Ruby 4.0.10
// through scripts/conformance/rubyspec/cmd/oracle.
//
// A native method that returns its receiver must return the subclass
// instance, not the builtin value it wraps: in MRI they are one object, so
// A.new([1]).each {} is the A itself. The conversions MRI answers with a
// BASE-class copy for a subclass receiver (String#to_s/#to_str, Hash#to_h,
// Array#to_a) must keep doing so, and a copy keeps the default value/proc.

const subclassSelfPrelude = `
class A < Array; end
class H < Hash; end
class S < String; end
class R < Range; end
def t(recv)
  r = yield recv
  p [r.class, r.equal?(recv)]
end
`

func TestSubclassSelfReturn(t *testing.T) {
	same := func(c string) string { return "[" + c + ", true]\n" }
	cases := []struct{ name, src, want string }{
		{"a_each", `t(A.new([1, 2])) { _1.each { } }`, same("A")},
		{"a_map_bang", `t(A.new([1])) { |x| x.map! { _1 } }`, same("A")},
		{"a_push", `t(A.new([1])) { _1.push(2) }`, same("A")},
		{"a_lshift", `t(A.new([1])) { _1 << 2 }`, same("A")},
		{"a_concat", `t(A.new([1])) { _1.concat([2]) }`, same("A")},
		{"a_sort_bang", `t(A.new([2, 1])) { _1.sort! }`, same("A")},
		{"a_select_bang", `t(A.new([1, 2])) { _1.select!(&:odd?) }`, same("A")},
		{"a_replace", `t(A.new([1])) { _1.replace([3]) }`, same("A")},
		{"a_fill", `t(A.new([1])) { _1.fill(0) }`, same("A")},
		{"a_each_with_index", `t(A.new([1])) { _1.each_with_index { } }`, same("A")},
		{"a_reverse_each", `t(A.new([1])) { _1.reverse_each { } }`, same("A")},
		{"a_to_ary", `t(A.new([1])) { _1.to_ary }`, same("A")},
		{"a_to_a", `t(A.new([1])) { _1.to_a }`, "[Array, false]\n"},
		{"a_entries", `t(A.new([1])) { _1.entries }`, "[Array, false]\n"},
		{"a_map", `t(A.new([1])) { |x| x.map { _1 } }`, "[Array, false]\n"},
		{"a_dup", `t(A.new([1])) { _1.dup }`, "[A, false]\n"},
		{"a_flatten_nochange", `t(A.new([1])) { _1.flatten! }`, "[NilClass, false]\n"},
		{"s_each_char", `t(S.new("ab")) { _1.each_char { } }`, same("S")},
		{"s_lshift", `t(S.new("a")) { _1 << "b" }`, same("S")},
		{"s_concat", `t(S.new("a")) { _1.concat("b") }`, same("S")},
		{"s_replace", `t(S.new("a")) { _1.replace("b") }`, same("S")},
		{"s_upcase_bang", `t(S.new("a")) { _1.upcase! }`, same("S")},
		{"s_each_line", `t(S.new("a\nb")) { _1.each_line { } }`, same("S")},
		{"s_force_encoding", `t(S.new("a")) { _1.force_encoding("UTF-8") }`, same("S")},
		{"s_uplus", `t(S.new("a")) { +_1 }`, same("S")},
		{"s_to_s", `t(S.new("a")) { _1.to_s }`, "[String, false]\n"},
		{"s_to_str", `t(S.new("a")) { _1.to_str }`, "[String, false]\n"},
		{"s_dup", `t(S.new("a")) { _1.dup }`, "[S, false]\n"},
		{"s_to_s_frozen", `r = S.new("ab").freeze.to_s; p [r.class, r.frozen?, r == "ab"]`, "[String, false, true]\n"},
		{"s_to_s_encoding", `p S.new("\xff".b).to_s.encoding`, "#<Encoding:BINARY (ASCII-8BIT)>\n"},
		{"h_each", `t(H[1, 2]) { _1.each { } }`, same("H")},
		{"h_merge_bang", `t(H[1, 2]) { _1.merge!(3 => 4) }`, same("H")},
		{"h_each_key", `t(H[1, 2]) { _1.each_key { } }`, same("H")},
		{"h_delete_if", `t(H[1, 2]) { _1.delete_if { false } }`, same("H")},
		{"h_replace", `t(H[1, 2]) { _1.replace(5 => 6) }`, same("H")},
		{"h_compare_by_identity", `t(H[1, 2]) { _1.compare_by_identity }`, same("H")},
		{"h_rehash", `t(H[1, 2]) { _1.rehash }`, same("H")},
		{"h_to_hash", `t(H[1, 2]) { _1.to_hash }`, same("H")},
		{"h_to_h", `t(H[1, 2]) { _1.to_h }`, "[Hash, false]\n"},
		{"s_alias_to_s", `class S2 < String; alias foo to_s; end; t(S2.new("a")) { _1.foo }`, "[String, false]\n"},
		{"s_alias_to_str", `class S3 < String; alias bar to_str; end; t(S3.new("a")) { _1.bar }`, "[String, false]\n"},
		{"h_alias_to_h", `class H2 < Hash; alias foo to_h; end; t(H2[1, 2]) { _1.foo }`, "[Hash, false]\n"},
		{"h_select", `t(H[1, 2]) { _1.select { true } }`, "[Hash, false]\n"},
		{"h_to_h_default_proc", `h = H.new { |hh, k| k * 2 }; r = h.to_h; p [r.class, r[5], r.default_proc.nil?]`, "[Hash, 10, false]\n"},
		{"h_to_h_default", `r = H.new(7).to_h; p [r.class, r[9], r.default]`, "[Hash, 7, 7]\n"},
		{"h_to_h_identity", `p H.new(7).compare_by_identity.to_h.compare_by_identity?`, "true\n"},
		{"h_to_h_block", `p H[1, 2].to_h { |k, v| [k, v] }.class`, "Hash\n"},
		{"hash_dup_default_proc", `g = Hash.new { 1 }; p [g.dup.default_proc.nil?, g.clone.default_proc.nil?, g.dup[0]]`, "[false, false, 1]\n"},
		{"hash_dup_default", `d = Hash.new(4); p [d.dup.default, d.clone.default]`, "[4, 4]\n"},
		{"h_dup_default_proc", `hd = H.new { 2 }; p [hd.dup.class, hd.dup.default_proc.nil?, hd.dup[0]]`, "[H, false, 2]\n"},
		{"r_each", `t(R.new(1, 3)) { |r| r.each { } }`, same("R")},
		{"r_reverse_each", `t(R.new(1, 3)) { |r| r.reverse_each { } }`, same("R")},
		{"r_step", `t(R.new(1, 3)) { |r| r.step(1) { } }`, same("R")},
		{"r_to_a", `p R.new(1, 3).to_a.class`, "Array\n"},
		// Go-side consumers of #to_hash/#to_ary must accept the subclass
		// instance those conversions now return (core/hash/constructor_spec).
		{"hash_brackets_of_h", `p [Hash[H[1, 2]].class, Hash[H[1, 2]]]`, "[Hash, {1 => 2}]\n"},
		{"h_brackets_of_hash", `p H[Hash[1, 2]].class`, "H\n"},
		{"hash_brackets_of_a", `p Hash[A[[1, 2]]]`, "{1 => 2}\n"},
		{"kernel_array_a", `p Array(A[1, 2]).class`, "A\n"},
		{"kernel_hash_h", `p Hash(H[a: 1]).class`, "H\n"},
		{"conv_user", `o = Object.new; def o.to_ary = A[1, 2]; def o.to_hash = H[a: 1]
p [Array(o).class, Hash(o).class, Hash[o].class]
x, y = o; p [x, y]
def kw(**k) = k; p kw(**o)`, "[A, H, Hash]\n[1, 2]\n{a: 1}\n"},
		{"to_h_block_pair_a", `p({a: 1}.to_h { |k, v| A[k, v] })`, "{a: 1}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := subclassSelfPrelude + tc.src
			if got := eval(t, src); got != tc.want {
				t.Errorf("src=%q\n got=%q\nwant=%q", tc.src, got, tc.want)
			}
		})
	}
}
