// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestFileStatEquality pins File::Stat#== and #<=> to MRI 4.0.10 (#632).
// File::Stat includes Comparable and defines <=> as rb_stat_cmp, which compares
// the modification times (file.c), so two stats of the same unchanged file are
// == through Comparable#==, whichever way the call is spelled. The expected
// values are MRI's output for the same programs.
func TestFileStatEquality(t *testing.T) {
	f := filepath.Join(t.TempDir(), "s.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pre := "f = " + strconv.Quote(f) + "\n"
	cases := []struct{ src, want string }{
		{`a = File.stat(f); b = File.stat(f)
p [a == b, a.==(b), a.send(:==, b), a != b]`, "[true, true, true, false]"},
		{`p File.stat(f) <=> File.stat(f)`, "0"},
		{`p File.stat(f) <=> 1`, "nil"},
		{`p File::Stat.include?(Comparable)`, "true"},
		{`p File.stat(f).method(:==).owner`, "Comparable"},
	}
	for _, c := range cases {
		if got := runSrc(t, pre+c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}

// TestFileStatCompareNanoseconds: rb_stat_cmp compares the whole mtime
// timespec, so two files modified within the same second still order by their
// nanoseconds. A seconds-only comparison answered 0 and made both == true.
func TestFileStatCompareNanoseconds(t *testing.T) {
	dir := t.TempDir()
	early, late := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for path, ns := range map[string]int{early: 100_000_000, late: 900_000_000} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(ns))
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(early)
	if err != nil {
		t.Fatal(err)
	}
	if fi.ModTime().Nanosecond() == 0 {
		t.Skip("filesystem keeps no sub-second mtime")
	}
	src := "a = File.stat(" + strconv.Quote(early) + "); b = File.stat(" + strconv.Quote(late) + ")\n" +
		"p [a <=> b, b <=> a, a == b, a < b]"
	if got, want := runSrc(t, src), "[-1, 1, false, true]"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
