// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm_test

import "testing"

// TestSingletonMethodNameErrorNamesTheReceiver: Object#singleton_method's
// NameError names the receiver itself (rb_obj_singleton_method, proc.c
// v4.0.9:2362, '%2$s'), not its class, and carries #name and #receiver. The
// receiver is rendered as error.c's name_err_mesg_to_str does: nil/true/false
// literally, a class or module by #name, anything else by #inspect through #to_s,
// and rb_any_to_s when #inspect raises. Expected output: MRI 4.0.10.
func TestSingletonMethodNameErrorNamesTheReceiver(t *testing.T) {
	checkCases(t, []runCase{
		{`class Foo; def inspect = "FOO!"; end
class Weird; def inspect = raise("no"); end
class Weird2; def inspect = 42; end
[Foo.new, Foo, Comparable, nil, false, 1, :sym, "str", [1], {a: 1}, Weird.new, Weird2.new, Class.new].each do |r|
  begin
    r.singleton_method(:nope)
  rescue NameError => e
    puts e.message.gsub(/0x\h+/, "0xX")
    puts "#{e.name.inspect} #{e.receiver.equal?(r)}"
  end
end
begin; singleton_method(:z); rescue NameError => e; puts e.message; end
class K; def self.inspect = "INSPECT"; end
c = Class.new; def c.name = raise("n")
m = Module.new; def m.name = raise("n"); def m.inspect = raise("i")
[true, K, c, m].each do |r|
  begin
    r.singleton_method(:nope)
  rescue NameError => e
    puts e.message.gsub(/0x\h+/, "0xX")
  end
end`,
			"undefined singleton method 'nope' for 'FOO!'\n:nope true\n" +
				"undefined singleton method 'nope' for 'Foo'\n:nope true\n" +
				"undefined singleton method 'nope' for 'Comparable'\n:nope true\n" +
				"undefined singleton method 'nope' for 'nil'\n:nope true\n" +
				"undefined singleton method 'nope' for 'false'\n:nope true\n" +
				"undefined singleton method 'nope' for '1'\n:nope true\n" +
				"undefined singleton method 'nope' for ':sym'\n:nope true\n" +
				"undefined singleton method 'nope' for '\"str\"'\n:nope true\n" +
				"undefined singleton method 'nope' for '[1]'\n:nope true\n" +
				"undefined singleton method 'nope' for '{a: 1}'\n:nope true\n" +
				"undefined singleton method 'nope' for '#<Weird:0xX>'\n:nope true\n" +
				"undefined singleton method 'nope' for '42'\n:nope true\n" +
				"undefined singleton method 'nope' for '#<Class:0xX>'\n:nope true\n" +
				"undefined singleton method 'z' for 'main'\n" +
				// true literally; a class by #name, not #inspect; a class whose #name
				// raises, and a module whose #name and #inspect both raise, fall back
				// to rb_any_to_s.
				"undefined singleton method 'nope' for 'true'\n" +
				"undefined singleton method 'nope' for 'K'\n" +
				"undefined singleton method 'nope' for '#<Class:0xX>'\n" +
				"undefined singleton method 'nope' for '#<Module:0xX>'\n"},
	})
}

// TestPublicMethodNameErrorNamesTheClassOf: Object#public_method raises
// through rb_print_undef / rb_print_inaccessible on CLASS_OF(receiver), so the
// NameError's #receiver is that class -- the singleton class when there is one,
// which a class receiver always has -- and the message names the visibility
// ("is private" / "is protected"), not "is not public". Expected output: MRI
// 4.0.10.
func TestPublicMethodNameErrorNamesTheClassOf(t *testing.T) {
	checkCases(t, []runCase{
		{`class Foo; private def priv; end; protected def prot; end; end
o = Foo.new
s = Object.new
def s.x; end
[[o, :nope], [Foo, :nope], [o, :priv], [o, :prot], [s, :nope], [nil, :nope]].each do |r, n|
  begin
    r.public_method(n)
  rescue NameError => e
    puts e.message.gsub(/0x\h+/, "0xX")
    puts "#{e.name.inspect} #{e.receiver.inspect.gsub(/0x\h+/, "0xX")}"
  end
end`,
			"undefined method 'nope' for class 'Foo'\n:nope Foo\n" +
				"undefined method 'nope' for class '#<Class:Foo>'\n:nope #<Class:Foo>\n" +
				"method 'priv' for class 'Foo' is private\n:priv Foo\n" +
				"method 'prot' for class 'Foo' is protected\n:prot Foo\n" +
				"undefined method 'nope' for class '#<Class:#<Object:0xX>>'\n:nope #<Class:#<Object:0xX>>\n" +
				"undefined method 'nope' for class 'NilClass'\n:nope NilClass\n"},
	})
}
