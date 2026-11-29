// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// requiredLabelLib is run through require and through load. Frames of native
// methods (Array#each, Kernel#require, ...) are filtered out: MRI reports them
// and rbgo does not yet, which is a separate gap from the label of the file's
// own top level.
const requiredLabelLib = `def lbl(e) = e.backtrace.map { _1.sub(/\A.*\//, "") }.grep_v(/'(Array|Kernel)#/)
begin; raise "top"; rescue => e; p lbl(e).first; end
begin; [1].each { [2].map { raise "nested" } }; rescue => e; p lbl(e).first(3); end
def m = [1].each { raise "in m" }
begin; m; rescue => e; p lbl(e).first(3); end
class C; [1].each { begin; raise "cb"; rescue => e; p lbl(e).first(3); end }; end
loc = caller_locations(0, 1).first
p [loc.label, loc.base_label]
l2 = proc { caller_locations(0, 1).first }.call
p [l2.label, l2.base_label]
`

// TestRequiredFileTopLevelLabel: the top level of a file run by require or
// load is labelled "<top (required)>" (load.c load_iseq_eval, v4.0.10:740/764),
// and so are the blocks written there ("block in <top (required)>"), on
// backtrace lines and on Location#label / #base_label alike. A method or class
// body inside the file keeps its own label. rbgo said "<main>" for all of
// these. Expected output: MRI 4.0.10 (rubydiff AGREE on the unfiltered labels).
func TestRequiredFileTopLevelLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lib.rb")
	if err := os.WriteFile(path, []byte(requiredLabelLib), 0o600); err != nil {
		t.Fatal(err)
	}
	one := `"lib.rb:2:in '<top (required)>'"
["lib.rb:3:in 'block (2 levels) in <top (required)>'", "lib.rb:3:in 'block in <top (required)>'", "lib.rb:3:in '<top (required)>'"]
["lib.rb:4:in 'block in Object#m'", "lib.rb:4:in 'Object#m'", "lib.rb:5:in '<top (required)>'"]
["lib.rb:6:in 'block in <class:C>'", "lib.rb:6:in '<class:C>'", "lib.rb:6:in '<top (required)>'"]
["<top (required)>", "<top (required)>"]
["block in <top (required)>", "<top (required)>"]
`
	got := eval(t, "require "+strconv.Quote(path)+"\nload "+strconv.Quote(path)+"\np caller_locations(0, 1).first.label")
	if want := one + one + "\"<main>\"\n"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
