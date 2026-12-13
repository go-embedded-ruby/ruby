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

// TestSubclassFreshResultClass covers the methods whose FRESH result MRI
// builds with rb_str_dup / rb_hash_dup (so it keeps the receiver's subclass),
// enumerators that must hand back the subclass instance, conversions that
// must accept a subclass, frozen-receiver refusals, and Marshal of a Range
// subclass. Every expected value was verified byte-for-byte against MRI Ruby
// 4.0.5 through scripts/conformance/rubyspec/cmd/oracle.
func TestSubclassFreshResultClass(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"s_uminus", `x = -S.new("a"); p [x.class, x.frozen?, x]`, "[S, true, \"a\"]\n"},
		{"s_uminus_frozen_same", `s = S.new("a").freeze; p (-s).equal?(s)`, "true\n"},
		{"s_dedup", `p S.new("a").dedup.class`, "S\n"},
		{"s_encode", `p S.new("a").encode("UTF-16LE").class`, "S\n"},
		{"s_b_base", `p S.new("a").b.class`, "String\n"},
		{"s_plus_base", `p (S.new("a") + "b").class`, "String\n"},
		{"h_compact", `p H[a: nil, b: 1].compact.then { [_1.class, _1] }`, "[H, {b: 1}]\n"},
		{"h_merge", `p H[a: 1].merge({b: 2}).class`, "H\n"},
		{"h_invert_base", `p H[a: 1].invert.class`, "Hash\n"},
		{"a_each_with_index_enum", `a = A[1, 2]; r = a.each.with_index { }; p [r.class, r.equal?(a)]`, "[A, true]\n"},
		{"h_each_with_index_enum", `h = H[a: 1]; r = h.each.with_index { }; p [r.class, r.equal?(h)]`, "[H, true]\n"},
		{"s_each_char_enum", `s = S.new("ab"); r = s.each_char.with_index { }; p [r.class, r.equal?(s)]`, "[S, true]\n"},
		{"kernel_hash_empty_a", `p [Hash(A[]), Hash([])]`, "[{}, {}]\n"},
		{"format_named_h", `p format("%{a}", H[a: 1])`, "\"1\"\n"},
		{"format_named_to_hash", `o = Object.new; def o.to_hash = H[a: 2]; p format("%{a}", o)`, "\"2\"\n"},
		{"format_named_to_hash_plain", `o = Object.new; def o.to_hash = {a: 3}; p format("%{a}", o)`, "\"3\"\n"},
		{"format_named_bad", `begin; format("%{a}", Object.new); rescue ArgumentError => e; p e.message; end`, "\"one hash required\"\n"},
		{"ivar_assign_frozen", `f = Object.new.freeze
begin; f.instance_eval { @x = 1 }; rescue => e; p e.class; end
p f.instance_variable_get(:@x)`, "FrozenError\nnil\n"},
		{"ivar_assign_frozen_method", `class C; def set = @x = 1; end
c = C.new.freeze; begin; c.set; rescue => e; p e.class; end`, "FrozenError\n"},
		{"extend_frozen", `f = Object.new.freeze; begin; f.extend(Comparable); rescue => e; p e.class; end; p f.singleton_class.include?(Comparable)`, "FrozenError\nfalse\n"},
		{"extend_frozen_type_first", `f = Object.new.freeze; begin; f.extend(1); rescue => e; p e.class; end`, "TypeError\n"},
		{"marshal_r", `p Marshal.dump(R.new(1, 2))`, "\"\\x04\\bo:\\x06R\\b:\\texclF:\\nbegini\\x06:\\bendi\\a\"\n"},
		{"marshal_r_load", `l = Marshal.load(Marshal.dump(R.new(1, 2))); p [l.class, l, l.frozen?]`, "[R, 1..2, false]\n"},
		{"marshal_r_ivar", `r = R.new(1, 3, true); r.instance_variable_set(:@tag, :x); p Marshal.dump(r)`,
			"\"\\x04\\bIo:\\x06R\\b:\\texclT:\\nbegini\\x06:\\bendi\\b\\x06:\\t@tag:\\x06x\"\n"},
		{"marshal_r_ivar_load", `r = R.new(1, 3, true); r.instance_variable_set(:@tag, :x)
l = Marshal.load(Marshal.dump(r)); p [l.class, l, l.instance_variable_get(:@tag)]`, "[R, 1...3, :x]\n"},
		{"marshal_r_shared", `r = R.new(1, 2); a = Marshal.load(Marshal.dump([r, r])); p a[0].equal?(a[1])`, "true\n"},
		{"marshal_range_plain", `p Marshal.dump(1..2)`, "\"\\x04\\bo:\\nRange\\b:\\texclF:\\nbegini\\x06:\\bendi\\a\"\n"},
		// singleton_class_of: nil/true extend their special singleton class,
		// the immediates have none (TypeError before any frozen check).
		{"extend_nil", `m = Module.new { def em; :em; end }; p nil.extend(m).em`, ":em\n"},
		{"extend_immediates", `[5, :s, 1.5, 10**40].each { |v| begin; v.extend(Comparable); rescue => e; p [e.class, e.message]; end }`,
			"[TypeError, \"can't define singleton\"]\n[TypeError, \"can't define singleton\"]\n[TypeError, \"can't define singleton\"]\n[TypeError, \"can't define singleton\"]\n"},
		{"regexp_dup_unfrozen", `r = /ab/; d = r.dup; p [r.frozen?, d.frozen?, d.equal?(r), r.clone.frozen?]`, "[true, false, false, true]\n"},
		{"format_named_basicobject", `o = BasicObject.new; def o.to_hash; {a: 1}; end; p(format("%<a>s", o))`, "\"1\"\n"},
		// #998 review: Marshal of an EMPTY Range subclass (no fields) used to
		// panic; MRI leaves nil..nil unfrozen and skips range_init.
		{"marshal_r_empty", `x = Marshal.load("\x04\bo:\x06R\x00"); p [x.begin, x.end, x.frozen?, x.class]`, "[nil, nil, false, R]\n"},
		{"marshal_range_empty", `x = Marshal.load("\x04\bo:\nRange\x00"); p [x.begin, x.end, x]`, "[nil, nil, nil..nil]\n"},
		{"marshal_r_bad_value", `begin; Marshal.load("\x04\bo:\x06R\b:\texclF:\nbegini\x06:\bend:\x06x"); rescue => e; p [e.class, e.message]; end`,
			"[ArgumentError, \"bad value for range\"]\n"},
		{"marshal_r_extra_field", `x = Marshal.load("\x04\bo:\x06R\t:\texclF:\nbegini\x06:\bendi\a:\a@zi\x06"); p [x, x.instance_variables]`, "[1..2, []]\n"},
		// No excl: range_init never runs, begin/end are dropped, nil..nil stays.
		{"marshal_r_no_excl", `x = Marshal.load("\x04\bo:\nRange\a:\nbegini\x06:\bendi\a"); p [x, x.frozen?]
class R2 < Range; end
y = Marshal.load("\x04\bo:\aR2\a:\nbegini\x06:\bendi\a"); p [y, y.class]`, "[nil..nil, false]\n[nil..nil, R2]\n"},
		// path2class: a Module where a class is required is refused by every
		// container type ('o', 'S', 'C', 'u', 'U', 'd'), never a panic.
		{"marshal_module_refused", `module MM; end
[["o", "\x04\bo:\aMM\x00"], ["C", "\x04\bC:\aMM\"\x00"], ["S", "\x04\bS:\aMM\x00"], ["u", "\x04\bu:\aMM\x00"], ["U", "\x04\bU:\aMM0"], ["d", "\x04\bd:\aMM0"]].each do |k, s|
  begin; Marshal.load(s); rescue => e; p [k, e.class, e.message]; end
end`, "[\"o\", ArgumentError, \"MM does not refer to class\"]\n[\"C\", ArgumentError, \"MM does not refer to class\"]\n[\"S\", ArgumentError, \"MM does not refer to class\"]\n[\"u\", ArgumentError, \"MM does not refer to class\"]\n[\"U\", ArgumentError, \"MM does not refer to class\"]\n[\"d\", ArgumentError, \"MM does not refer to class\"]\n"},
		// An interned String (fstring) has no singleton class at all.
		{"fstring_singleton_refused", `m = Module.new
[-> { (-"zz").extend(m) }, -> { (-"zy").singleton_class }, -> { (-"zx").define_singleton_method(:q) { 1 } }].each do |f|
  begin; f.call; rescue => e; p [e.class, e.message]; end
end
begin; "b".dup.freeze.extend(m); rescue => e; p e.class; end`, "[TypeError, \"can't define singleton\"]\n[TypeError, \"can't define singleton\"]\n[TypeError, \"can't define singleton\"]\nFrozenError\n"},
		{"h_merge_compact_ivars", `h = H[a: 1]; h.instance_variable_set(:@t, 1); h.instance_variable_set(:@u, 2)
p [h.merge({}).instance_variables, h.compact.instance_variables]`, "[[:@t, :@u], [:@t, :@u]]\n"},
		{"format_to_hash_bad", `class TBad; def to_hash = 5; end
begin; format("%{a}", TBad.new); rescue => e; p [e.class, e.message]; end`, "[TypeError, \"can't convert TBad to Hash (TBad#to_hash gives Integer)\"]\n"},
		{"range_first_n_beginless", `begin; (..3).first(2); rescue => e; p [e.class, e.message]; end`, "[RangeError, \"cannot get the first element of beginless range\"]\n"},
		// TYPE_UCLASS over a Range keeps range_loader's freeze (MRI never dumps
		// this form itself; a Range subclass dumps as 'o').
		{"marshal_uclass_range_frozen", `x = Marshal.load("\x04\bC:\x06Ro:\nRange\b:\texclF:\nbegini\x06:\bendi\a"); p [x.class, x, x.frozen?]
y = Marshal.load("\x04\bC:\x06Ro:\nRange\x07:\nbegini\x06:\bendi\a"); p [y, y.frozen?]`, "[R, 1..2, true]\n[nil..nil, false]\n"},
		// Marshal's extmod path is rb_extend_object: it runs before freeze: true
		// freezes the object, and it fires no `extended` hook.
		{"marshal_extended_freeze", `module EM; def em; :em; end; end
module EH; def self.extended(o); $hk = true; end; end
o = Object.new.extend(EM); o.instance_variable_set(:@a, "s")
l = Marshal.load(Marshal.dump(o), freeze: true)
p [l.frozen?, l.em, l.instance_variable_get(:@a).frozen?]
d = Marshal.dump(Object.new.extend(EH)); $hk = false; Marshal.load(d); p $hk`, "[true, :em, true]\nfalse\n"},
		{"marshal_extended_immediate", `module EI; end
["\x04\be:\aEIi\x06", "\x04\be:\aEI:\x06s", "\x04\be:\aEI0"].each do |s|
  begin; v = Marshal.load(s); p [v, v.singleton_class.include?(EI)]; rescue => e; p [e.class, e.message]; end
end`, "[TypeError, \"can't define singleton\"]\n[TypeError, \"can't define singleton\"]\n[nil, true]\n"},
		{"extend_no_args", `begin; Object.new.extend; rescue => e; p [e.class, e.message]; end`,
			"[ArgumentError, \"wrong number of arguments (given 0, expected 1+)\"]\n"},
		{"extend_hook_and_class", `module XH; def self.extended(o); $xo = o; end; def xh; :xh; end; end
class XC; end; XC.extend(XH); p [$xo, XC.xh, true.extend(XH).xh]`, "[XC, :xh, :xh]\n"},
		{"range_each_float_endless", `begin; (1.5..).each { break }; rescue => e; p e.message; end
begin; (1.5..).take(2); rescue => e; p e.message; end`, "\"can't iterate from Float\"\n\"can't iterate from Float\"\n"},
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
