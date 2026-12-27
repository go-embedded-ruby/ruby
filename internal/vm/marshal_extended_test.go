package vm_test

import "testing"

// TestMarshalExtendedRecord pins the 'e' (TYPE_EXTENDED) record on both sides
// against MRI 4.0.10 (marshal.c w_extended and the TYPE_EXTENDED case of
// r_object0): prepended singleton modules, modules an extending module
// includes, an 'e' record naming a class, and the extmod stack handed through
// 'e', 'I' and 'U'. Every expected value was produced by the reference ruby.
func TestMarshalExtendedRecord(t *testing.T) {
	const pre = `
def try
  p yield
rescue Exception => e
  p [e.class, e.message]
end
class K; end
class KS < K; end
module M; def m = :m; end
module N; def n = :n; end
module P; include N; def p = :p; end
module ML
  def marshal_load(x) = @x = [:ml, x]
  def x = @x
end
def anc(o) = o.singleton_class.ancestors.take_while { _1 != Object }.map { _1.singleton_class? ? "sc" : _1.to_s }
`
	cases := []struct{ name, src, want string }{
		// --- dump -------------------------------------------------------------
		{"dump_prepend",
			`o = K.new; o.singleton_class.prepend(M); p Marshal.dump(o)`,
			`"\x04\be:\x06Me:\x06Ko;\x06\x00"` + "\n"},
		{"dump_prepend_and_extend",
			`o = K.new; o.singleton_class.prepend(M); o.extend(N); p Marshal.dump(o)`,
			`"\x04\be:\x06Me:\x06Ke:\x06No;\x06\x00"` + "\n"},
		{"dump_prepend_transitive",
			`o = K.new; o.singleton_class.prepend(P); p Marshal.dump(o)`,
			`"\x04\be:\x06Pe:\x06Ne:\x06Ko;\a\x00"` + "\n"},
		{"dump_extend_transitive",
			`o = K.new; o.extend(P); p Marshal.dump(o)`,
			`"\x04\be:\x06Pe:\x06No:\x06K\x00"` + "\n"},
		{"dump_extend_two",
			`o = K.new; o.extend(M); o.extend(N); p Marshal.dump(o)`,
			`"\x04\be:\x06Ne:\x06Mo:\x06K\x00"` + "\n"},
		{"dump_anonymous_prepend",
			`o = K.new; o.singleton_class.prepend(Module.new); try { Marshal.dump(o) }`,
			`[TypeError, "can't dump anonymous class #<Module:0x`},

		// --- load: a class name prepends --------------------------------------
		{"load_prepend",
			`o = Marshal.load("\x04\be:\x06Me:\x06Ko;\x06\x00"); p [o.m, anc(o)]`,
			`[:m, ["M", "sc", "K"]]` + "\n"},
		{"load_prepend_two",
			`o = Marshal.load("\x04\be:\x06Me:\x06Ne:\x06Ko:\x06K\x00"); p [o.m, anc(o)]`,
			`[:m, ["M", "N", "sc", "K"]]` + "\n"},
		{"load_prepend_frozen",
			`o = Marshal.load("\x04\be:\x06Me:\x06Ko:\x06K\x00", freeze: true); p [o.frozen?, o.m, anc(o)]`,
			`[true, :m, ["M", "sc", "K"]]` + "\n"},
		{"load_prepend_transitive",
			`o = Marshal.load(Marshal.dump(K.new.tap { _1.singleton_class.prepend(P) })); p [o.p, anc(o)]`,
			`[:p, ["P", "N", "sc", "K"]]` + "\n"},
		{"load_extend_transitive",
			`o = Marshal.load(Marshal.dump(K.new.extend(P))); p [o.p, anc(o)]`,
			`[:p, ["sc", "P", "N", "K"]]` + "\n"},
		{"load_class_only",
			`o = Marshal.load("\x04\be:\x06Ko:\x06K\x00"); p [o.class, anc(o)]`,
			`[K, ["sc", "K"]]` + "\n"},
		{"load_prepend_differs_string",
			`try { Marshal.load("\x04\be:\x06K\"\x06a") }`,
			`[ArgumentError, "prepended class K differs from class String"]` + "\n"},
		{"load_prepend_differs_subclass",
			`try { Marshal.load("\x04\be:\x06Ko:\x07KS\x00") }`,
			`[ArgumentError, "prepended class K differs from class KS"]` + "\n"},
		{"load_prepend_differs_singleton",
			`try { Marshal.load("\x04\be:\x06Ke:\x06Mo:\x06K\x00") }`,
			`[ArgumentError, "prepended class K differs from class K"]` + "\n"},
		{"load_prepend_differs_class",
			`try { Marshal.load("\x04\be:\x06Kc\x06K") }`,
			`[ArgumentError, "prepended class K differs from class Class"]` + "\n"},
		{"load_prepend_differs_module",
			`try { Marshal.load("\x04\be:\x06Km\x06M") }`,
			`[ArgumentError, "prepended class K differs from class Module"]` + "\n"},
		// A class's CLASS_OF is its metaclass, so even "Class" differs.
		{"load_prepend_class_named_class",
			`try { Marshal.load("\x04\be:\x0aClassc\x06K") }`,
			`[ArgumentError, "prepended class Class differs from class Class"]` + "\n"},
		// A plain module has no metaclass: "Module" then a module loads it.
		{"load_prepend_module_named_module",
			`p Marshal.load("\x04\be:\x0bModulem\x06M")`,
			"M\n"},
		{"load_prepend_immediate",
			`try { Marshal.load("\x04\be:\x0cIntegeri\x06") }`,
			`[TypeError, "can't define singleton"]` + "\n"},
		{"load_not_a_class",
			`X = 1; try { Marshal.load("\x04\be:\x06Xo:\x06K\x00") }`,
			`[TypeError, "X does not refer to class/module"]` + "\n"},

		// --- load: the extmod stack through 'I' and 'U' -----------------------
		{"load_extend_through_ivar",
			`s = Marshal.load("\x04\bIe:\x06M\"\x06a\x06:\x06ET"); p [s, s.m, s.encoding]`,
			`["a", :m, #<Encoding:UTF-8>]` + "\n"},
		{"load_extend_user_marshal",
			`o = Marshal.load("\x04\be:\x07MLU:\x06Ki\x06"); p [o.x, o.singleton_class.include?(ML)]`,
			`[[:ml, 1], true]` + "\n"},
		{"load_extend_not_leaking",
			`p Marshal.load("\x04\b[\x07e:\x07MLo:\x06K\x00o:\x06K\x00").map { _1.singleton_class.include?(ML) }`,
			`[true, false]` + "\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := eval(t, pre+c.src)
			if c.name == "dump_anonymous_prepend" {
				if len(got) < len(c.want) || got[:len(c.want)] != c.want {
					t.Errorf("got=%q want prefix %q", got, c.want)
				}
				return
			}
			if got != c.want {
				t.Errorf("src=%q\n got=%q\nwant=%q", c.src, got, c.want)
			}
		})
	}
}
