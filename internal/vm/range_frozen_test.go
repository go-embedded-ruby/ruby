// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm_test

import (
	"strings"
	"testing"
)

// Every expected value below was verified byte-for-byte against MRI Ruby 4.0.10
// (ruby 4.0.10 (2026-11-19 revision a704b7cd95)) through
// scripts/conformance/rubyspec/cmd/oracle.
//
// MRI's range.c freezes a Range in exactly one place, range_init:
//
//	if (CLASS_OF(range) == rb_cRange) { rb_obj_freeze(range); }
//
// range_init runs for every literal and rb_range_new, for Range#initialize
// (Range.new, Range.allocate + initialize) and for the Marshal loader, after
// range_modify has refused a frozen receiver (FrozenError) or an already
// initialized one (NameError "'initialize' called twice"). #dup copies a Range
// without its frozen flag; a Range subclass instance is never frozen.

// TestRangeFrozen covers which Ranges are born frozen and which are not.
func TestRangeFrozen(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"literal", `p((1..2).frozen?)`, "true\n"},
		{"literal_excl", `p((1...2).frozen?)`, "true\n"},
		{"endless", `p((1..).frozen?)`, "true\n"},
		{"beginless", `p((..1).frozen?)`, "true\n"},
		{"nil_nil", `p((nil..nil).frozen?)`, "true\n"},
		{"string", `p(("a".."b").frozen?)`, "true\n"},
		{"float", `p((1.0..2.0).frozen?)`, "true\n"},
		{"variables", `a = 3; p((a..a).frozen?)`, "true\n"},
		{"eval_literal", `p(eval("(3..4)").frozen?)`, "true\n"},
		{"range_new", `p(Range.new(1, 2).frozen?)`, "true\n"},
		{"range_new_excl", `p(Range.new(1, 2, true).frozen?)`, "true\n"},
		{"allocate_init", `
r = Range.allocate
r.send(:initialize, 1, 2)
p(r, r.frozen?)`, "1..2\ntrue\n"},
		{"subclass_new", `
class R < Range; end
p(R.new(1, 2).frozen?)`, "false\n"},
		{"subclass_dup_clone", `
class R < Range; end
p(R.new(1, 2).dup.frozen?, R.new(1, 2).clone.frozen?)`, "false\nfalse\n"},
		{"dup", `p((1..2).dup.frozen?)`, "false\n"},
		{"dup_is_copy", `r = (1..2); p(r.dup.equal?(r), r.dup == r)`, "false\ntrue\n"},
		{"clone", `p((1..2).clone.frozen?)`, "true\n"},
		{"clone_unfrozen", `p((1..2).clone(freeze: false).frozen?)`, "false\n"},
		{"dup_then_freeze", `d = (1..2).dup; d.freeze; p(d.frozen?)`, "true\n"},
		{"dup_ivar_and_singleton", `
d = (1..2).dup
d.instance_variable_set(:@x, 5)
def d.hi = :hi
p(d.instance_variable_get(:@x), d.hi)`, "5\n:hi\n"},
		{"marshal", `p(Marshal.load(Marshal.dump(1..2)).frozen?)`, "true\n"},
		{"marshal_of_dup", `p(Marshal.load(Marshal.dump((1..2).dup)).frozen?)`, "true\n"},
		{"marshal_subclass", `
class R < Range; end
p(Marshal.load(Marshal.dump(R.new(1, 2))).frozen?)`, "false\n"},
		{"to_a_unfrozen", `p((1..2).to_a.frozen?)`, "false\n"},
		{"step_unfrozen", `p(1.step(3).frozen?)`, "false\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := eval(t, tc.src); got != tc.want {
				t.Errorf("src=%q\n got=%q\nwant=%q", tc.src, got, tc.want)
			}
		})
	}
}

// TestRangeFrozenRefusals covers range_modify: FrozenError on a frozen Range,
// NameError on an unfrozen one that already has its bounds.
func TestRangeFrozenRefusals(t *testing.T) {
	cases := []struct{ name, src, class, msg string }{
		{"ivar_on_literal", `(1..2).instance_variable_set(:@a, 1)`, "FrozenError", "can't modify frozen Range: 1..2"},
		{"singleton_on_literal", `def (1..2).foo = 1`, "FrozenError", "can't modify frozen Range: 1..2"},
		{"init_literal", `(1..2).send(:initialize, 3, 4)`, "FrozenError", "can't modify frozen Range: 1..2"},
		{"init_allocated_twice", `
r = Range.allocate
r.send(:initialize, 1, 2)
r.send(:initialize, 3, 4)`, "FrozenError", "can't modify frozen Range: 1..2"},
		{"init_dup", `(1..2).dup.send(:initialize, 3, 4)`, "NameError", "'initialize' called twice"},
		{"init_clone_unfrozen", `(1..2).clone(freeze: false).send(:initialize, 3, 4)`, "NameError", "'initialize' called twice"},
		{"init_subclass_twice", `
class R < Range; end
R.new(1, 2).send(:initialize, 3, 4)`, "NameError", "'initialize' called twice"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := runErr(t, tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.class) || !strings.Contains(err.Error(), tc.msg) {
				t.Errorf("src=%q: got err=%v, want %s %q", tc.src, err, tc.class, tc.msg)
			}
		})
	}
}
