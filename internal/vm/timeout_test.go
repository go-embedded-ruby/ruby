// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import "testing"

// TestTimeout covers Timeout.timeout returning the block's value, the block
// receiving the limit as its argument (MRI yields sec: `yield(sec)`), and
// Timeout::Error resolving for `rescue`. Expected output: MRI 4.0.10.
func TestTimeout(t *testing.T) {
	cases := []struct{ src, want string }{
		{`require "timeout"; p(Timeout.timeout(5) { 123 })`, "123"},
		{`require "timeout"; Timeout.timeout(5) { |s| p s }`, "5"},
		// nil and 0 run the block with no deadline, and still yield sec.
		{`require "timeout"; Timeout.timeout(nil) { |s| p s }; Timeout.timeout(0) { |s| p s }`, "nil\n0"},
		{`require "timeout"
begin
  Timeout.timeout(-1) {}
rescue ArgumentError => e
  p e.message
end`, `"Timeout sec must be a non-negative number"`},
		// No block: the gem's `yield` raises LocalJumpError.
		{`require "timeout"
begin
  Timeout.timeout(5)
rescue LocalJumpError => e
  p e.class
end`, "LocalJumpError"},
		// Timeout::Error < RuntimeError, so a targeted rescue catches it.
		{`require "timeout"
begin
  raise Timeout::Error, "boom"
rescue Timeout::Error => e
  p e.message
end`, `"boom"`},
		// a bare rescue also catches it (StandardError descendant).
		{`require "timeout"
begin
  raise Timeout::Error, "x"
rescue => e
  p e.class.name
end`, `"Timeout::Error"`},
		{`require "timeout"; p Timeout::ExitException.superclass, Timeout::VERSION`, "Exception\n\"0.6.0\""},
		// include Timeout gives a private #timeout.
		{`require "timeout"
class X; include Timeout; def go = timeout(1) { :inc }; end
p X.new.go
p X.private_method_defined?(:timeout)`, ":inc\ntrue"},
	}
	for _, c := range cases {
		if got := runSrc(t, c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}

// TestTimeoutIsEnforced is issue #803: the deadline used to be ignored, so a
// block that blocked ran to completion (or forever) and Timeout.timeout
// returned normally. A block that BLOCKS is now interrupted at the deadline by
// the watcher thread's Thread#raise, as MRI's timeout gem does. The bound below
// only says the 2-second sleep was cut short; it is loose on purpose so a
// loaded machine cannot flake it. Expected output: MRI 4.0.10.
func TestTimeoutIsEnforced(t *testing.T) {
	cases := []struct{ src, want string }{
		{`require "timeout"
s = Process.clock_gettime(Process::CLOCK_MONOTONIC)
begin
  Timeout.timeout(0.2) { sleep 2 }
  p :no_raise
rescue Timeout::Error => e
  p [e.class, e.message, Process.clock_gettime(Process::CLOCK_MONOTONIC) - s < 1.9]
end`, `[Timeout::Error, "execution expired", true]`},
		// An explicit class and message are raised as given.
		{`require "timeout"
begin
  Timeout.timeout(0.2, ArgumentError, "custom") { Queue.new.pop }
rescue ArgumentError => e
  p [e.class, e.message]
end`, `[ArgumentError, "custom"]`},
		// Without a class, the block sees Timeout::ExitException, an Exception, so
		// its bare `rescue` does not swallow the timeout.
		{`require "timeout"
r = begin
  Timeout.timeout(0.2) do
    begin
      sleep 2
    rescue
      :rescued_inside
    end
  end
rescue Timeout::Error
  :outer
end
p r`, ":outer"},
		// A block that finishes in time is not interrupted afterwards.
		{`require "timeout"
p Timeout.timeout(0.2) { :fast }
sleep 0.4
p :still_alive`, ":fast\n:still_alive"},
	}
	for _, c := range cases {
		if got := runSrc(t, c.src); got != c.want {
			t.Fatalf("src=%q got=%q want=%q", c.src, got, c.want)
		}
	}
}
