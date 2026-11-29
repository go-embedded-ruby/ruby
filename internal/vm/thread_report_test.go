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

// threadReportProgram is run from a required FILE: Thread#to_s names the file
// and line of the thread's block, and a block with no file has no such field.
// The backtrace label is masked ('[^']*'): the label of a required file's top
// level is a separate defect, and this test is about the report.
const threadReportProgram = `require "stringio"
def report
  $stderr = StringIO.new
  yield
  $stderr.string.lines.first(2)
ensure
  $stderr = STDERR
end
l = report { Thread.new { raise ArgumentError, "a1" }.join rescue nil }
puts l[0].sub(/0x\h{16}/, "X").sub(/ \S+:(\d+) run>/, ' F:\1 run>')
puts l[1].sub(/\A\S+?:(\d+):in '[^']*'/, 'F:\1')
l = report do
  Thread.new { Thread.current.name = "w"; raise IOError, "named" }.join rescue nil
end
puts l[0].sub(/0x\h{16}/, "X").sub(/ \S+:(\d+) run>/, ' F:\1 run>')
p report { Thread.new { Thread.current.report_on_exception = false; raise "q" }.join rescue nil }
Thread.report_on_exception = false
p report { Thread.new { raise "q" }.join rescue nil }
Thread.report_on_exception = true
t = Thread.new do
  :x
end
t.join
puts t.to_s.sub(/0x\h{16}/, "X").sub(/ \S+:(\d+) /, ' F:\1 ')
`

// TestThreadReportOnException: a thread that dies of an unhandled exception
// while its report_on_exception is true writes "<Thread#to_s> terminated with
// exception (report_on_exception is true):" and the error to $stderr, as
// thread.c thread_start_func_2 (v4.0.10:733-739) does; the per-thread flag and
// the class-level default (which a new thread inherits) both silence it. #to_s
// carries a 16-digit address and the block's FIRST line (20 for a do-block
// spanning 20-22). Expected output: MRI 4.0.10, rubydiff AGREE on the same
// program required from a file.
func TestThreadReportOnException(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.rb")
	if err := os.WriteFile(path, []byte(threadReportProgram), 0o600); err != nil {
		t.Fatal(err)
	}
	got := eval(t, "require "+strconv.Quote(path))
	want := "#<Thread:X F:9 run> terminated with exception (report_on_exception is true):\n" +
		"F:9: a1 (ArgumentError)\n" +
		"#<Thread:X@w F:13 run> terminated with exception (report_on_exception is true):\n" +
		"[]\n[]\n" +
		"#<Thread:X F:20 dead>\n"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// TestThreadReportSkipsSystemExit: thread_start_func_2 reports neither a
// SystemExit nor a subclass of it (the rb_obj_is_kind_of branch, thread.c
// v4.0.10:726); the join still re-raises it. Expected output: MRI 4.0.10.
func TestThreadReportSkipsSystemExit(t *testing.T) {
	checkCases(t, []runCase{
		{`$stderr = $stdout
t = Thread.new { raise SystemExit.new(4, "bye") }
begin; t.join; rescue SystemExit => e; p [e.class, e.status]; end
t = Thread.new { exit 5 }
begin; t.join; rescue SystemExit => e; p [e.class, e.status]; end
puts "end"`, "[SystemExit, 4]\n[SystemExit, 5]\nend\n"},
	})
}
