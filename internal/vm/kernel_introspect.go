package vm

import (
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// registerVersionConstants installs the RUBY_* version/platform constants. The
// engine is reported as "ruby" (MRI) so app code that branches on RUBY_ENGINE —
// Puppet, Rails and most gems guard MRI-only paths with `RUBY_ENGINE == "ruby"`
// — takes the standard CRuby path. The version targets the project's Ruby 3.4
// compatibility goal, a real version string so guards like
// `if RUBY_VERSION >= "3.0"` pass.
// rubyVersion, releaseDate and revision are package level so that RUBY_DESCRIPTION
// and the `rbgo -v` banner cannot disagree: one source, two readers. They were
// function-local, which is how a CLI ends up printing a version the running VM
// does not report.
const (
	rubyVersion = "4.0.10"
	releaseDate = "2026-11-19"
	revision    = "a704b7cd95a42cc0cf5f307137bf3aac0285b915"
)

// Description is RUBY_DESCRIPTION, which is exactly what `ruby -v` and
// `ruby --version` print -- measured against MRI 4.0.7, where all three are the
// same string byte for byte.
func Description() string { return "ruby " + rubyVersion + " [" + rubyPlatform() + "]" }

func (vm *VM) registerVersionConstants() {
	version := rubyVersion

	// The Ruby module, new in Ruby 4.0: "the Ruby module that contains portable
	// information among implementations. The constants defined here are aliased
	// in the toplevel with +RUBY_+ prefix" (version.c, Init_version at tag
	// v4.0.9).
	//
	// ⛔ ONE OBJECT, TWO NAMES — this is the whole of it. version.c does not
	// define the pair twice; it defines each value once and installs it under
	// both names:
	//
	//	static inline void
	//	define_ruby_const(VALUE mod, const char *name, VALUE value, bool toplevel)
	//	{
	//	    if (toplevel) {
	//	        rb_define_global_const(name, value);   // RUBY_VERSION
	//	        name += rb_strlen_lit("RUBY_");
	//	    }
	//	    rb_define_const(mod, name, value);         // Ruby::VERSION
	//	}
	//
	// which is why core/builtin_constants asserts `Ruby::VERSION.should.equal?
	// (RUBY_VERSION)` — `equal?` is IDENTITY, not equality. Two separate frozen
	// strings holding the same bytes would satisfy `==` and fail every one of
	// those nine examples, and the failure would read as "the constant is
	// wrong" rather than "it is a different object". Hence define() below: the
	// value is built once, by one expression, and the two names cannot drift.
	mRuby := newClass("Ruby", nil)
	mRuby.isModule = true
	vm.consts["Ruby"] = mRuby
	define := func(name string, v object.Value) {
		vm.consts["RUBY_"+name] = v
		mRuby.consts[name] = v
	}

	// Every RUBY_* String constant is frozen. version.c's Init_version at tag
	// v3_4_0 builds each one through
	//     #define MKSTR(name) rb_obj_freeze(rb_usascii_str_new_static(ruby_##name, sizeof(ruby_##name)-1))
	//     rb_define_global_const("RUBY_VERSION", MKSTR(version));
	// so core/builtin_constants asserts `.should.frozen?` on all nine; rbgo only
	// froze RUBY_RELEASE_DATE and RUBY_REVISION.
	versionStr := object.NewFrozenStringView(version)
	define("VERSION", versionStr)
	define("ENGINE", object.NewFrozenStringView("ruby"))
	// The SAME object as VERSION, as in version.c, which passes the one `version`
	// VALUE to both: `rb_define_const(mRuby, "ENGINE_VERSION", version)`.
	define("ENGINE_VERSION", versionStr)
	define("PATCHLEVEL", object.IntValue(0))
	define("PLATFORM", object.NewFrozenStringView(rubyPlatform()))
	define("DESCRIPTION", object.NewFrozenStringView(Description()))
	define("COPYRIGHT", object.NewFrozenStringView("ruby - Copyright (C) 1993-2026 Yukihiro Matsumoto"))
	// RUBY_RELEASE_DATE and RUBY_REVISION describe the MRI release this runtime
	// targets, and both are frozen Strings (core/builtin_constants asserts the
	// class and the frozen-ness of each). version.h at tag v3_4_1 builds
	// RUBY_RELEASE_DATE out of RUBY_RELEASE_YEAR/MONTH/DAY and takes RUBY_REVISION
	// from the generated revision.h, i.e. the tagged commit: ruby/ruby v4.0.10 is
	// a704b7cd95a42cc0cf5f307137bf3aac0285b915, released 2026-11-19 (both read
	// from MRI 4.0.10 itself, not guessed; RUBY_PATCHLEVEL is 0 there too).
	define("RELEASE_DATE", object.NewFrozenStringView(releaseDate))
	define("REVISION", object.NewFrozenStringView(revision))
	vm.registerRbConfig(version)
}

// rbconfigGOOS reports the build OS used to pick RbConfig's EXEEXT (".exe" on
// Windows). It is a package var so a test can drive the Windows branch on any
// host: that branch is otherwise unreachable off Windows (and the non-Windows
// path unreachable on Windows), so the seam keeps the function at 100% on every
// platform's coverage gate.
var rbconfigGOOS = func() string { return runtime.GOOS }

// registerRbConfig installs the RbConfig module (require "rbconfig") with a
// CONFIG Hash holding the build-configuration keys app code reads — Puppet looks
// up ruby_install_name / bindir / EXEEXT, and tooling reads rubylibdir. The
// values describe this pure-Go runtime as an MRI build so MRI-shaped lookups
// resolve.
func (vm *VM) registerRbConfig(version string) {
	mod := newClass("RbConfig", nil)
	mod.isModule = true
	vm.consts["RbConfig"] = mod

	cfg := object.NewHash()
	exeext := ""
	if rbconfigGOOS() == "windows" {
		exeext = ".exe"
	}
	for k, v := range map[string]string{
		"ruby_install_name": "ruby",
		"RUBY_INSTALL_NAME": "ruby",
		"bindir":            "/usr/bin",
		"EXEEXT":            exeext,
		"ruby_version":      version,
		"host_os":           runtime.GOOS,
		"host_cpu":          runtime.GOARCH,
		"rubylibdir":        "/usr/lib/ruby",
	} {
		cfg.Set(object.NewString(k), object.NewString(v))
	}
	mod.consts["CONFIG"] = cfg
}

// rubyPlatform renders a Ruby-style platform triple from the Go build target,
// e.g. "arm64-darwin", "x86_64-linux".
func rubyPlatform() string { return rubyPlatformFor(runtime.GOARCH, runtime.GOOS) }

// rubyPlatformFor maps a (GOARCH, GOOS) pair to a Ruby-style platform triple. It
// is split out from rubyPlatform so the arch/os normalisations are testable on
// any host.
func rubyPlatformFor(arch, os string) string {
	switch arch {
	case "amd64":
		arch = "x86_64"
	case "386":
		arch = "i686"
	}
	if os == "wasip1" || os == "js" {
		os = "wasm"
	}
	return arch + "-" + os
}

// registerKernelIntrospection installs Kernel#caller, #at_exit and #__method__.
func (vm *VM) registerKernelIntrospection() {
	// __method__: the definition-original name of the method the call sits in, or
	// nil at the top level / in a class body. It is native and pushes no frame, so
	// the top of frameMethods is its caller's pair; it reports orig, so an aliased
	// method still reports the name its body was defined under. Transparent through
	// blocks and eval, which inherit the enclosing method's pair.
	vm.cObject.define("__method__", func(vm *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		if name := vm.currentMethodCtx().orig; name != "" {
			return object.Symbol(name)
		}
		return object.NilV
	})

	// __callee__: like __method__ but the name the method was *called* by — the
	// alias for an aliased method, and otherwise identical. nil at the top level /
	// in a class body; transparent through blocks and eval.
	vm.cObject.define("__callee__", func(vm *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		if name := vm.currentMethodCtx().callee; name != "" {
			return object.Symbol(name)
		}
		return object.NilV
	})
	// __method__ and __callee__ are private instance methods in MRI (callable only
	// without an explicit receiver).
	vm.setInstanceVisibility(vm.cObject, "__method__", visPrivate)
	vm.setInstanceVisibility(vm.cObject, "__callee__", visPrivate)
	// MRI defines them as Kernel module functions: a private instance method of
	// Kernel and a public method on the Kernel module itself. The bodies run on
	// Object (above); mirroring the records onto Kernel makes the introspection
	// reflect that (Kernel.private_instance_methods / .public_methods).
	for _, name := range []string{"__method__", "__callee__"} {
		fn := vm.cObject.methods[name].native
		vm.cKernel.methods[name] = &Method{name: name, owner: vm.cKernel, native: fn, vis: visPrivate}
		vm.cKernel.smethods[name] = &Method{name: name, owner: vm.cKernel, native: fn}
	}

	// block_given? / iterator? are METHODS in MRI, not only the compiler's
	// optimised instruction: rb_define_global_function("iterator?",
	// rb_f_iterator_p, 0) and rb_define_global_function("block_given?",
	// rb_f_block_given_p, 0) sit side by side in Init_vm_eval (vm_eval.c
	// ruby_4_0:2879-2880). MRI keeps BOTH — the specialised instruction the
	// compiler emits for the bareword AND the real method — so `send(:block_given?)`,
	// `method(:block_given?)` and Kernel.private_instance_methods all work. rbgo
	// had only the instruction (OpBlockGiven), which is why every one of those
	// raised NoMethodError, and why Kernel.private_instance_methods(false) said
	// false where MRI says true.
	//
	// The body is rb_f_block_given_p (vm_eval.c ruby_4_0:2810-2817): it asks about
	// the frame vm_get_ruby_level_caller_cfp lands on — the CALLING Ruby frame —
	// and not about itself. callerBlockGiven is that walk; registering a body that
	// reported its own block would answer wrongly for every caller.
	vm.cObject.define("block_given?", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) != 0 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 0)", len(args))
		}
		return object.Bool(vm.callerBlockGiven())
	})
	// rb_f_iterator_p is rb_f_block_given_p behind a deprecation notice
	// (vm_eval.c ruby_4_0:2826-2831). rb_warn_deprecated reports only when the
	// :deprecated warning category is enabled — off by default since Ruby 3 —
	// which is why `iterator?` is silent under a plain `ruby file.rb` and speaks
	// under `ruby -W:deprecated`. Both measured on ruby 4.0.5.
	vm.cObject.define("iterator?", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) != 0 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 0)", len(args))
		}
		// ⛔ This used to test the category alone and write the string itself,
		// which warned where MRI is silent ($VERBOSE = nil) and handed a
		// Warning.warn override `category: nil`. warnDeprecated is MRI's own
		// gate; both divergences were measured against 4.0.7 before the change.
		vm.warnDeprecated("iterator? is deprecated; use block_given? instead")
		return object.Bool(vm.callerBlockGiven())
	})
	// Both are rb_define_global_function, i.e. the module-function split: a PRIVATE
	// instance method and a public singleton on Kernel. `Object.new.block_given?`
	// therefore raises "private method 'block_given?' called for …" rather than
	// "undefined method", and `Kernel.block_given?` answers false. Both measured.
	// Kernel#local_variables is rb_f_local_variables (vm_eval.c
	// ruby_4_0:2755-2787), installed by rb_define_global_function alongside the
	// two above. It was DEFERRED until the Binding walked its enclosing scopes,
	// deliberately: its body IS that walk, so shipping it first would have shipped
	// a method that answered [] inside a block where ruby 4.0.5 answers [:y] —
	// an MRI-divergent method rather than a missing one.
	//
	// It reads the caller's frame for the same reason Kernel#binding does: a native
	// pushes no frame, so the top of the stack is the calling Ruby frame — the cfp
	// vm_get_ruby_level_caller_cfp lands on. Sharing localVariableNames with
	// Binding#local_variables is not a convenience: in MRI the two ARE the same
	// collection, and letting them drift is how they would come to disagree about
	// shadowing or about the order.
	vm.cObject.define("local_variables", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) != 0 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 0)", len(args))
		}
		return vm.callerBinding().localVariableNames()
	})

	for _, name := range []string{"block_given?", "iterator?", "local_variables"} {
		vm.setInstanceVisibility(vm.cObject, name, visPrivate)
		fn := vm.cObject.methods[name].native
		vm.cKernel.methods[name] = &Method{name: name, owner: vm.cKernel, native: fn, vis: visPrivate}
		vm.cKernel.smethods[name] = &Method{name: name, owner: vm.cKernel, native: fn}
	}

	// caller(start=1, length=nil) / caller(range): a best-effort backtrace as a
	// String array, listed nearest-first. Like MRI, `start` omits that many
	// innermost levels (caller == caller(1) drops the frame that called caller;
	// caller(0) keeps it), `length` caps the count, and a Range selects levels the
	// way Array#[] slices caller(0). A start past the top returns nil (distinct from
	// []). Without source line tracking the line is 0.
	vm.cObject.define("caller", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		frames, present := vm.callerSlice(args)
		if !present {
			return object.NilV
		}
		return object.NewArrayFromSlice(frames)
	})

	// caller_locations(start=1, length=nil) / caller_locations(range): like #caller
	// but each level is a Thread::Backtrace::Location value object (answering #path,
	// #lineno, #label, #absolute_path, #to_s) instead of a plain String. It shares
	// #caller's argument handling exactly, including the nil-for-overshoot result.
	vm.cObject.define("caller_locations", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		frames, present := vm.callerSlice(args)
		if !present {
			return object.NilV
		}
		locs := make([]object.Value, len(frames))
		for i, f := range frames {
			locs[i] = vm.backtraceLocation(f.ToS())
		}
		return object.NewArrayFromSlice(locs)
	})

	// __FILE__: the path of the file currently executing. During a require it is
	// the required file's absolute path; at the top level it is the script path
	// ($0). MRI exposes __FILE__ as a keyword the parser substitutes at compile
	// time; here it is a Kernel method returning the same value, which covers the
	// common top-level / module-body uses (File.dirname(__FILE__), __dir__).
	vm.cObject.define("__FILE__", func(vm *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.NewString(vm.currentFile())
	})
	// __dir__: the directory of the file currently executing, CANONICALIZED. MRI's
	// f_current_dirname (r4-eval.c:2148) is rb_file_dirname of
	// rb_current_realfilepath(), and the documented contract says so in as many
	// words -- "the canonicalized absolute path of the directory of the file from
	// which this method is called. It means symlinks in the path is resolved. The
	// return value equals to File.dirname(File.realpath(__FILE__))".
	//
	// That is NOT File.dirname(__FILE__): __FILE__ is the path as the file was
	// NAMED, and the two differ whenever any component is a symlink -- and one
	// always is here, since /tmp is a symlink to private/tmp on macOS. rbgo
	// answered the lexical dirname of __FILE__, so __dir__ and every path built
	// from it disagreed with MRI for any script reached through a link.
	//
	// currentRealDir falls back to the spelled path when the file has no recorded
	// realpath, which is MRI's answer too: eval("__dir__", nil, "foo/bar.rb") is
	// "foo" in ruby 4.0.5, the lexical dirname of a name that is on no disk.
	vm.cObject.define("__dir__", func(vm *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		d := vm.currentRealDir()
		if d == "" {
			return object.NilV
		}
		return object.NewString(d)
	})

	// __LINE__ is deliberately NOT defined here. It is a keyword in MRI, not a
	// method: the compiler substitutes the current source line as an Integer
	// literal (see compileCall). Defining a Kernel method of that name as well
	// would answer `self.__LINE__` and `1.send(:__LINE__)`, which raise
	// NoMethodError in ruby 4.0.5 — the method that used to stand in for the
	// missing line map made both of those silently return 0.

	// at_exit: register a block to run when the program finishes normally, in
	// LIFO order. Returns the block as a Proc, as MRI does.
	vm.cObject.define("at_exit", func(vm *VM, _ object.Value, _ []object.Value, blk *Proc) object.Value {
		if blk == nil {
			// MRI raises ArgumentError("called without a block"), not a LocalJumpError.
			raise("ArgumentError", "called without a block")
		}
		vm.atExit = append(vm.atExit, blk)
		return blk
	})

	// Kernel#exit(status = true) raises SystemExit, which unwinds to the top
	// (running at_exit handlers there). MRI's rb_f_exit (process.c) accepts 0..1
	// arguments, maps the status through exit_status_code and raises
	// SystemExit.new(status, "exit") — so the status the program asked to stop
	// with survives to the rescuer. Puppet's exit_on_fail calls exit(code) after
	// logging and then reads the code back off the SystemExit, so discarding it
	// was a real loss, not just a spec gap.
	//
	// exit!(status = false) differs only in its default (EXIT_FAILURE) and in
	// skipping at_exit handlers; the embedded host has no process to _exit() from,
	// so it unwinds the same way. Both are also reachable as Kernel.exit /
	// Kernel.exit! — rehomeKernelMethods mirrors the records onto Kernel's
	// singleton for every name in kernelModuleFunctionNames (builtins.go).
	vm.cObject.define("exit", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		return vm.raiseSystemExit(vm.exitStatusArg(args, 0), "exit")
	})
	vm.cObject.define("exit!", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		return vm.raiseSystemExitImmediate(vm.exitStatusArg(args, 1), "exit")
	})
	// abort(message = nil): MRI's rb_f_abort (process.c) puts the message —
	// through StringValue, so a non-String converts with #to_str — on $stderr and
	// then raises SystemExit.new(EXIT_FAILURE, message); with no argument it
	// exits EXIT_FAILURE with the plain "exit" message. Unlike exit, the status is
	// never taken from the argument.
	vm.cObject.define("abort", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) > 1 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 0..1)", len(args))
		}
		if len(args) == 1 {
			msg := vm.coerceToString(args[0])
			fmt.Fprintln(vm.errOut, msg)
			return vm.raiseSystemExit(1, msg)
		}
		return vm.raiseSystemExit(1, "exit")
	})
}

// exitStatusArg reads Kernel#exit / #exit!'s optional status argument, applying
// MRI's arity check (0..1) and exit_status_code mapping (process.c): true is
// EXIT_SUCCESS (0), false is EXIT_FAILURE (1), and anything else goes through
// NUM2INT — an Integer passes, a Float truncates through #to_int, and a String,
// nil or Array (none of which define #to_int) is a TypeError. dflt is the code
// for a bare call: 0 for exit, 1 for exit!.
func (vm *VM) exitStatusArg(args []object.Value, dflt int64) int64 {
	if len(args) > 1 {
		raise("ArgumentError", "wrong number of arguments (given %d, expected 0..1)", len(args))
	}
	if len(args) == 0 {
		return dflt
	}
	switch args[0] {
	case object.Value(object.True):
		return 0
	case object.Value(object.False):
		return 1
	}
	return vm.toIntCoerce(args[0])
}

// raiseSystemExit raises the SystemExit that Kernel#exit / #exit! / #abort stop
// the program with, built as MRI's rb_exit does it —
// SystemExit.new(status, message) — so #status reports the requested code and
// #message the requested text. It never returns; the object.Value result type
// only lets it be the tail expression of a native method body.
func (vm *VM) raiseSystemExit(status int64, message string) object.Value {
	exc := vm.send(vm.consts["SystemExit"].(*RClass), "new",
		[]object.Value{object.IntValue(status), object.NewString(message)}, nil)
	panic(vm.excError(vm.captureBacktrace(exc)))
}

// registerKernelDelegates installs the Kernel global functions whose behaviour
// CRuby defines by forwarding to another object. MRI declares each with
// rb_define_global_function (io.c:15615-15628, process.c), which makes it a
// private instance method reachable without a receiver AND — through the
// Kernel module_function split rehomeKernelMethods applies — a public method on
// the Kernel module; the names are listed in kernelModuleFunctionNames
// (builtins.go) so the split covers them.
//
// Every body here forwards through vm.send to the object CRuby forwards to, so
// a spec that stubs ARGF.gets (core/kernel/gets_spec) or replaces IO.select
// sees its replacement run, exactly as MRI's `forward(argf, idGets, …)` does.
func (vm *VM) registerKernelDelegates() {
	// Kernel#gets / #readline / #readlines read the ARGV-concatenated input
	// stream: rb_f_gets, rb_f_readline and rb_f_readlines (io.c) all
	// `forward(argf, …)` when the receiver is not ARGF itself.
	for _, name := range []string{"gets", "readline", "readlines"} {
		meth := name
		vm.cObject.define(meth, func(vm *VM, _ object.Value, args []object.Value, blk *Proc) object.Value {
			return vm.send(vm.consts["ARGF"], meth, args, blk)
		})
	}

	// Kernel#select is IO.select under another name (rb_f_select, io.c, shares
	// select_call with rb_io_s_select).
	vm.cObject.define("select", func(vm *VM, _ object.Value, args []object.Value, blk *Proc) object.Value {
		return vm.send(vm.consts["IO"], "select", args, blk)
	})

	// Kernel#spawn is Process.spawn (rb_f_spawn, process.c).
	vm.cObject.define("spawn", func(vm *VM, _ object.Value, args []object.Value, blk *Proc) object.Value {
		return vm.send(vm.consts["Process"], "spawn", args, blk)
	})

	// Kernel#syscall invokes a system call by number. A pure-Go, CGO-free runtime
	// has no portable way to do that, which is the situation CRuby itself is in
	// on a platform without syscall(2): io.c ends with
	// `#define rb_f_syscall rb_f_notimplement`, and rb_f_notimplement raises
	// NotImplementedError with this message shape (error.c). MRI 4.0.5 on darwin
	// answers exactly this.
	vm.cObject.define("syscall", func(_ *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		return raise("NotImplementedError", "syscall() function is unimplemented on this machine")
	})

	// Kernel#` (backquote): rb_f_backquote (io.c) takes exactly one argument,
	// puts it through StringValue (so a non-String is converted with #to_str, and
	// anything else is a TypeError) and returns the command's output. The command
	// runs through the same runShellCommand the `%x{…}`/backtick *literal* uses
	// (OpXStr), so the two spellings cannot drift apart.
	vm.cObject.define("`", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) != 1 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 1)", len(args))
		}
		return object.NewString(vm.runShellCommand(vm.coerceToString(args[0])))
	})

	// Kernel#global_variables lists every defined global as a Symbol
	// (rb_f_global_variables, variable.c, walks rb_global_tbl). The stored
	// globals are this VM's table; the process/exception specials specialGvar
	// answers out of VM state rather than the table ($!, $0, $$) are always
	// defined, so they are listed too when the table has no slot for them. MRI's
	// order is the global table's internal one and unspecified; sorting keeps the
	// answer stable across calls (Go map iteration is randomised).
	vm.cObject.define("global_variables", func(vm *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		names := make([]string, 0, len(vm.globals)+len(alwaysDefinedGvars))
		for n := range vm.globals {
			names = append(names, n)
		}
		for _, n := range alwaysDefinedGvars {
			if _, ok := vm.globals[n]; !ok {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		out := make([]object.Value, len(names))
		for i, n := range names {
			out[i] = object.Symbol(n)
		}
		return object.NewArrayFromSlice(out)
	})
}

// alwaysDefinedGvars are the globals specialGvar answers from VM state instead
// of the vm.globals table, so they are defined even with no slot in it. Kernel#
// global_variables adds them to the table's names.
var alwaysDefinedGvars = []string{"$!", "$0", "$$"}

// currentFile returns the path of the file currently executing: the innermost
// file being required, or the top-level script path ($0) when none is on the
// require stack. It backs Kernel#__FILE__ / #__dir__.
func (vm *VM) currentFile() string {
	if n := len(vm.fileStack); n > 0 {
		return vm.fileStack[n-1]
	}
	return vm.scriptName
}

// currentMethodCtx returns the __method__/__callee__ pair of the frame on top of
// the stack — the Ruby frame that called the native introspection method (a
// native pushes no frame). exec always pushes a frame (even for top-level / class
// bodies, whose pair is empty and reports nil) before any native can run, so the
// stack is never empty here; this backs Kernel#__method__ / #__callee__ directly.
func (vm *VM) currentMethodCtx() frameMethod {
	return vm.frameMethods[len(vm.frameMethods)-1]
}

// callerSlice selects the levels Kernel#caller / #caller_locations return from the
// argument list, applying MRI's semantics over caller(0) — backtraceFrames(0),
// the current frame stack nearest-first. A Range slices that list exactly like
// Array#[] (endless, beginless and negative bounds included); an Integer start
// (default 1) omits that many innermost levels, with an optional non-negative
// length cap. A negative start/length is an ArgumentError, as MRI; a start past
// the top of the stack yields (nil, false) so the caller returns Ruby nil,
// distinct from an empty array (an exactly-past-the-end start yields []). The
// start/length are coerced through #to_int, so a Float level truncates.
func (vm *VM) callerSlice(args []object.Value) ([]object.Value, bool) {
	full := vm.backtraceFrames(0)
	fullArr := object.NewArrayFromSlice(full)
	// Range form: forward to Array#[], which already handles every bound shape.
	if len(args) >= 1 {
		if _, isRange := args[0].(*object.Range); isRange {
			res := vm.send(fullArr, "[]", []object.Value{args[0]}, nil)
			if object.IsNil(res) {
				return nil, false
			}
			return res.(*object.Array).Elems, true
		}
	}
	start := int64(1)
	if len(args) >= 1 {
		start = vm.toIntCoerce(args[0])
	}
	if start < 0 {
		raise("ArgumentError", "negative level (%d)", start)
	}
	// A start-only call is caller(0)[start..]: at most len(full) elements from
	// start, which Array#[](start, len(full)+1) yields with the right nil/[] edges.
	length := int64(len(full)) + 1
	if len(args) >= 2 && !object.IsNil(args[1]) {
		length = vm.toIntCoerce(args[1])
		if length < 0 {
			raise("ArgumentError", "negative size (%d)", length)
		}
	}
	res := vm.send(fullArr, "[]", []object.Value{object.IntValue(start), object.IntValue(length)}, nil)
	if object.IsNil(res) {
		return nil, false
	}
	return res.(*object.Array).Elems, true
}

// backtraceFrames renders the current frame stack as an MRI-shaped backtrace
// (innermost-first), skipping the `skip` innermost frames. Each entry is
// "<file>:<line>:in '<label>'": the file is the frame's recorded ISeq file
// (falling back to the executing script name, then "(rbgo)"/"-e" when none is
// known), the line is where that frame has got to, and the label is the frame's
// method name (or "<main>" for top-level / block bodies).
//
// The line used to be the literal 0, because the parser AST carried no source
// positions; it is now frameLine(i), which is MRI's calc_lineno over the
// frame's (iseq, pc) pair. A frame that still cannot be placed renders 0, and
// location_format (vm_backtrace.c v3_4_0:446) omits the ":0" entirely in that
// case — so the line is only in the string when there is one to report.
//
// It generalises both Kernel#caller (skip 1, dropping its own native caller's
// frame) and exception capture at raise time (skip 0). GVL-guarded via the VM.
func (vm *VM) backtraceFrames(skip int) []object.Value {
	top := len(vm.frameNames) - 1 - skip
	if top < 0 {
		return nil // nothing left to report after the skip
	}
	out := make([]object.Value, 0, top+1)
	for i := top; i >= 0; i-- {
		where := vm.frameLabel(i)
		out = append(out, object.NewString(formatBacktraceEntry(vm.frameFileLabel(i), vm.frameLine(i), where)))
	}
	return out
}

// frameLabel is the label frame i reports — MRI's calculate_iseq_label
// (vm_backtrace.c v3_4_0:229) for the cases this VM can answer.
//
// A method frame carries its name in frameNames. Every other kind carries "",
// and used to render "<main>" whatever it was: a class body, a module body, a
// singleton-class body and a block all claimed to be the top level. The ISeq
// knows which it is — the compiler already names it — so the label comes from
// there, which is where MRI reads it too (body->location.label).
//
// The one rewrite is the singleton-class body. The compiler calls that scope
// "<singleton class>", while MRI's label for it is "singleton class" without
// the brackets; core/thread/backtrace/location/base_label_spec.rb accepts
// either spelling, but MRI prints the bare one, so that is what is printed.
//
// The recognised names are a WHITELIST, not a fallthrough, and that is the
// whole of the care needed here: an ISeq's Name is not always a label ("(eval)",
// "(irb)", "(erb)" name embedder entry points). Anything not on the list is the
// top level by another name, and reports "<main>". A required or loaded file's
// top level is "<top (required)>" (labelRequiredTop), which is on the list.
func (vm *VM) frameLabel(i int) string {
	if name := vm.frameNames[i]; name != "" {
		// MRI's label for a method frame is the ISeq's location.label — the name
		// the body was DEFINED under — so an aliased method reports the ORIGINAL
		// name, not the alias it was reached through. frameNames carries the
		// called name (__callee__); frameMethods carries both, and orig is the
		// half MRI prints.
		if vm.frameStacksAligned() && vm.frameMethods[i].orig != "" {
			name = vm.frameMethods[i].orig
		}
		return vm.qualifiedFrameLabel(i, "", name)
	}
	if i < len(vm.frameCode) && vm.frameCode[i].iseq != nil {
		switch n := vm.frameCode[i].iseq.Name; {
		case n == "<singleton class>":
			return "singleton class"
		case n == requiredTopLabel:
			return n
		case strings.HasPrefix(n, "<class:"), strings.HasPrefix(n, "<module:"):
			return n
		case strings.HasPrefix(n, "block in "), strings.HasPrefix(n, "block ("):
			// calculate_iseq_label recurses THROUGH the block decoration: the owner
			// prefix belongs to the method the block was written in, and the
			// "block in " / "block (N levels) in " it carries is re-attached in
			// front of the qualified name.
			qual, base := splitBlockQualifier(n)
			return vm.qualifiedFrameLabel(i, qual, base)
		}
	}
	return "<main>"
}

// qualifiedFrameLabel puts MRI's owner prefix in front of a frame's method name
// and re-attaches the block decoration qual in front of the result.
//
// This is rb_gen_method_name (vm_backtrace.c v3_4_0:205) reached through
// calculate_iseq_label (:229), which every backtrace label goes through:
// location_label (:285) and location_to_str (:460) both call it, so the prefix
// is on Thread::Backtrace::Location#label, on Kernel#caller and on the lines of
// an exception's backtrace alike. `def foo` at the top level does not report
// "foo", it reports "Object#foo".
//
// Only a METHOD label takes a prefix. A class or module body ("<class:C>"), the
// top level ("<main>"), a required file's top level and a singleton-class body
// are ISEQ_TYPE_CLASS/TOP in MRI, whose branch of calculate_iseq_label returns
// location.label untouched — so a base that is not a method name is returned as
// it came, with its decoration.
func (vm *VM) qualifiedFrameLabel(i int, qual, base string) string {
	if base == "" || strings.HasPrefix(base, "<") {
		return qual + base
	}
	owner, singleton, ok := vm.frameOwner(i, base)
	if !ok {
		return qual + base
	}
	return qual + genMethodName(owner, singleton, base)
}

// frameOwner works out the module a frame's method is defined on, and whether it
// is a singleton (class) method, so qualifiedFrameLabel can pick between the "#"
// and "." forms. It reports ok == false when the frame has no owner to name, in
// which case the label keeps the bare method name — which is also MRI's answer
// whenever rb_gen_method_name cannot resolve one.
//
// MRI reads the owner off the frame's callable method entry (loc->cme->owner).
// rbgo records no cme per frame; what it records is frameCrefs[i], the lexical
// scope the frame runs under, which for a `def` IS the class the method landed
// on — exec is handed m.owner as its definee and stores that as the cref. The
// two part company only for a method defined under class_eval / module_exec,
// where the def target and the textual nesting differ and the cref follows the
// nesting; such a frame finds no matching entry below and keeps its bare name
// rather than claiming a wrong owner.
//
// The `def self.foo` case needs the second return value rather than
// owner.isSingleton: rbgo files a class method under the CLASS (C.smethods),
// with owner == C, where MRI files it under C's singleton class. Which of the
// two tables holds the name is therefore what says "#" from "." — and looking
// it up is also what makes an aliased or module_function'd name resolve, since
// both tables are keyed by the name the label already carries.
func (vm *VM) frameOwner(i int, base string) (*RClass, bool, bool) {
	if !vm.frameStacksAligned() {
		return nil, false, false
	}
	cref := vm.frameCrefs[i]
	if cref == nil {
		return nil, false, false
	}
	// A `class << X` body's definee IS the singleton class, which is the shape
	// MRI always has. rb_gen_method_name unwraps it to the attached object and
	// uses the "." form, but ONLY when that object is itself a class or module.
	//
	// In rbgo that condition is exactly metaOf. A class's or module's singleton
	// records its subject there; `attached` holds the object of a PER-OBJECT
	// singleton, and ensureSingleton refuses to make one of those for a class
	// (`case *RClass: return nil, false` — classes use metaClass() instead), so
	// attached is never a class or module and a second branch testing for one
	// would be unreachable. A per-object singleton has no owner to name and its
	// methods report the bare name — rb_gen_method_name's own fallthrough.
	if cref.isSingleton {
		if t := cref.metaOf; t != nil {
			return t, true, true
		}
		return nil, false, false
	}
	// The instance table is consulted first because the singleton entry can be a
	// COPY of it: module_function files one Method in both, so a name present in
	// both is a module function, whose two call paths rbgo cannot tell apart from
	// the frame alone (MRI distinguishes them by the cme the call resolved to).
	// The instance form is the one the definition itself created.
	if _, ok := cref.methods[base]; ok {
		return cref, false, true
	}
	if _, ok := cref.smethods[base]; ok {
		return cref, true, true
	}
	return nil, false, false
}

// frameStacksAligned reports whether frameCrefs and frameMethods still mirror
// frameNames one-for-one, which is what makes index i mean the same frame in all
// three. exec pushes and pops them together, and every unwind that restores one
// restores the others — except at three sites outside this wave's files that
// truncate frameNames ALONE (internal/vm/find.go, irb_bind.go and pstore.go,
// each a catch/throw-style depth restore; the fourth, Kernel#catch in this file,
// is fixed here). A frame index is not meaningful across such a drift, so the
// label falls back to the bare method name rather than reporting SOME OTHER
// frame's owner: losing the prefix is a visible, honest degradation where
// printing a wrong owner would not be.
func (vm *VM) frameStacksAligned() bool {
	return len(vm.frameCrefs) == len(vm.frameNames) && len(vm.frameMethods) == len(vm.frameNames)
}

// genMethodName is rb_gen_method_name (vm_backtrace.c v3_4_0:205): a method
// label is qualified by its owner's name — "Owner#name" for an instance method,
// "Owner.name" for a singleton one — but ONLY when that name is permanent.
//
// Permanence is not a detail. MRI takes the name through rb_mod_name0, which
// reports classname() together with RCLASS_EXT(klass)->permanent_classpath
// (variable.c v3_4_0:104), and drops the prefix entirely when the path is
// missing or not permanent. An anonymous class therefore labels its methods
// with the bare name rather than with a name that would change the moment the
// class were bound to a constant. rbgo's RClass.named is that flag.
func genMethodName(owner *RClass, singleton bool, name string) string {
	if owner == nil || !owner.named || owner.name == "" {
		return name
	}
	if singleton {
		return owner.name + "." + name
	}
	return owner.name + "#" + name
}

// formatBacktraceEntry renders one backtrace line.
//
// It is MRI's location_format (vm_backtrace.c v3_4_0:446), including the part
// that is easy to miss: the ":%d" is appended only `if (lineno != 0)`. A frame
// with no line reports "path:in 'label'", not "path:0:in 'label'" — so an
// unplaceable frame says nothing about its line rather than claiming line zero.
func formatBacktraceEntry(file string, line int, label string) string {
	if line == 0 {
		return file + ":in '" + label + "'"
	}
	return file + ":" + strconv.Itoa(line) + ":in '" + label + "'"
}

// frameFileLabel returns the file portion of a backtrace entry for frame i: the
// frame's own ISeq file when stamped, otherwise the running script name, and
// finally "-e" for a `-e` one-liner or "(rbgo)" when no file is known at all.
func (vm *VM) frameFileLabel(i int) string {
	if f := vm.frameFiles[i]; f != "" {
		return f
	}
	switch vm.scriptName {
	case "":
		return "(rbgo)"
	case "-e":
		return "-e"
	default:
		return vm.scriptName
	}
}

// runAtExit is this VM's interpreter teardown — MRI's rb_ec_teardown (eval.c),
// which has the same two jobs in this order: run the registered at_exit blocks
// in LIFO order (rb_ec_exec_end_proc), then let every open IO reach disk
// (rb_objspace_call_finalizer, whose fptr_finalize fflushes each one). A raise
// inside a handler is swallowed so the remaining handlers still run (MRI reports
// it but keeps going); other control-flow signals propagate.
//
// The order is MRI's and it matters: a file an at_exit handler itself writes is
// flushed, because the flush comes second.
func (vm *VM) runAtExit() {
	// Kernel#exit! / Process.exit! runs none of them: process.c rb_f_exit_bang
	// calls _exit(2), which is precisely "terminate without running the exit
	// handlers". Measured against MRI 4.0.5: `at_exit { puts "x" }; exit!(4)`
	// prints nothing and exits 4.
	//
	// _exit(2) skips the IO flush too — it is the libc exit handlers and the
	// object-space finalizer that it bypasses, not just the Ruby ones — so an
	// unflushed buffer is LOST under exit!, and this return is what reproduces
	// that. Measured against MRI 4.0.7, writing 12 bytes to a file and never
	// closing it: `exit` leaves 12 bytes on disk, `exit!` leaves 0.
	if vm.exitImmediate {
		vm.atExit = nil
		vm.openFiles = nil
		return
	}
	for i := len(vm.atExit) - 1; i >= 0; i-- {
		vm.runAtExitOne(vm.atExit[i])
	}
	vm.atExit = nil
	vm.flushOpenFiles()
}

func (vm *VM) runAtExitOne(blk *Proc) {
	defer func() {
		if r := recover(); r != nil {
			if rerr, ok := r.(RubyError); ok {
				// An at_exit handler that itself calls exit sets the process's status,
				// and overrides one an earlier exit had already asked for: eval.c
				// rb_ec_cleanup reads ec->errinfo AFTER rb_ec_teardown has run the
				// handlers, and exiting_split gives that reading (mode0) precedence
				// over the pre-teardown one (mode1). Measured against MRI 4.0.5:
				// `at_exit { exit 7 }; exit 3` exits 7, and `at_exit { exit 7 }` on a
				// program that ends normally exits 7 too.
				if vm.isSystemExit(rerr.Class) {
					vm.terminalExit = &rerr
				}
				return // swallow: a failing at_exit hook must not abort the others
			}
			panic(r)
		}
	}()
	vm.callBlock(blk, nil)
}

// gvarTraceIvar names the Kernel-module ivar holding the Kernel#trace_var hook
// table (a Hash of Symbol global name -> Array of commands, most recent first).
// Parking it on the module rather than in a VM field keeps the cost at zero for
// the overwhelming majority of programs: the ivar is created by the first
// trace_var call and never exists otherwise.
const gvarTraceIvar = "@__gvar_traces"

// gvarTraces returns the trace table, creating it when create is set. A read
// with no table yet reports nil, which is the fast path every ordinary global
// assignment takes.
func (vm *VM) gvarTraces(create bool) *object.Hash {
	if h, ok := vm.cKernel.ivars[gvarTraceIvar].(*object.Hash); ok {
		return h
	}
	if !create {
		return nil
	}
	// newClass always allocates the ivar table, so cKernel's is never nil.
	h := object.NewHash()
	vm.cKernel.ivars[gvarTraceIvar] = h
	return h
}

// fireGvarTraces runs the hooks registered for name, most recently added first,
// passing the newly assigned value. variable.c v3_4_0 rb_gvar_set_entry runs the
// trace list AFTER the variable's setter has stored the value, and trace_ev
// walks entry->var->trace from the head — which rb_f_trace_var pushes onto — so
// the last hook registered is the first to run. A command that is not callable
// is a String of Ruby source, which rb_trace_eval hands to rb_eval_cmd_kw.
func (vm *VM) fireGvarTraces(name string, v object.Value) {
	h := vm.gvarTraces(false)
	if h == nil {
		return
	}
	cmds, ok := h.Get(object.Symbol(name))
	if !ok {
		return
	}
	arr, ok := cmds.(*object.Array)
	if !ok {
		return
	}
	for _, cmd := range append([]object.Value(nil), arr.Elems...) {
		if s, isStr := cmd.(*object.String); isStr {
			vm.send(vm.main, "eval", []object.Value{s}, nil)
			continue
		}
		vm.send(cmd, "call", []object.Value{v}, nil)
	}
}

// registerGvarTracing installs Kernel#trace_var and Kernel#untrace_var, the
// hooks that fire when a global is assigned. Reference: ruby/ruby v3_4_0
// variable.c rb_f_trace_var / rb_f_untrace_var / rb_gvar_set_entry.
func (vm *VM) registerGvarTracing() {
	// trace_var(name, cmd = nil, &block): register cmd (or the block) to run on
	// every assignment to the named global, and return nil. rb_f_trace_var takes
	// the block through rb_block_proc() when no command is given, so a call with
	// neither raises ArgumentError "tried to create Proc object without a block";
	// an explicit nil command means untrace_var instead. The name is not
	// validated (MRI runs it through rb_to_id, which accepts any symbol/string).
	vm.cObject.define("trace_var", func(vm *VM, _ object.Value, args []object.Value, blk *Proc) object.Value {
		if len(args) < 1 || len(args) > 2 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 1..2)", len(args))
		}
		name := nameArg(args[0])
		var cmd object.Value = object.NilV
		if len(args) == 2 {
			cmd = args[1]
		}
		if object.IsNil(cmd) {
			if blk == nil {
				if len(args) == 2 {
					// An explicit nil command: rb_f_trace_var delegates to
					// rb_f_untrace_var with the same arguments.
					return vm.send(vm.main, "untrace_var", args[:1], nil)
				}
				raise("ArgumentError", "tried to create Proc object without a block")
			}
			cmd = blk
		}
		h := vm.gvarTraces(true)
		key := object.Symbol(name)
		var elems []object.Value
		if prev, ok := h.Get(key); ok {
			if a, isArr := prev.(*object.Array); isArr {
				elems = a.Elems
			}
		}
		h.Set(key, object.NewArrayFromSlice(append([]object.Value{cmd}, elems...)))
		return object.NilV
	})

	// untrace_var(name, cmd = nil): remove the hooks registered for the global and
	// return them as an Array — all of them, or just the one equal to cmd. A name
	// that is neither traced nor a defined global is a NameError, as
	// rb_f_untrace_var's rb_find_global_entry failure is. Removing a command that
	// was never registered returns nil.
	vm.cObject.define("untrace_var", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) < 1 || len(args) > 2 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 1..2)", len(args))
		}
		name := nameArg(args[0])
		key := object.Symbol(name)
		h := vm.gvarTraces(false)
		var elems []object.Value
		if h != nil {
			if prev, ok := h.Get(key); ok {
				if a, isArr := prev.(*object.Array); isArr {
					elems = a.Elems
				}
			}
		}
		if elems == nil {
			// No hooks: a global with no entry at all is rb_find_global_entry's
			// NameError, while a defined-but-untraced one yields the empty Array
			// rb_f_untrace_var builds from an empty trace list (witnessed:
			// `$tv = nil; p untrace_var(:$tv)` prints [] on ruby 4.0.5). With a
			// command to remove, the walk finds nothing and the answer is nil.
			if _, defined := vm.globals[canonicalGvar(name)]; !defined {
				vm.raiseNameError("undefined global variable "+name, name, nil) // MRI records none: #receiver raises ArgumentError
			}
			if len(args) == 2 && !object.IsNil(args[1]) {
				return object.NilV
			}
			return object.NewArray()
		}
		if len(args) == 2 && !object.IsNil(args[1]) {
			for i, cmd := range elems {
				if cmd == args[1] {
					h.Set(key, object.NewArrayFromSlice(append(append([]object.Value(nil), elems[:i]...), elems[i+1:]...)))
					return object.NewArray(cmd)
				}
			}
			return object.NilV
		}
		h.Delete(key)
		return object.NewArrayFromSlice(append([]object.Value(nil), elems...))
	})
}

// ExitDisposition is how a terminal exception ends the process. It is the result
// of eval_error.c's exiting_split, the function rb_ec_cleanup calls to split an
// uncaught exception into "exit with this status", "die by this signal" and
// "print this exception first":
//
//	SystemExit          -> EXITING_WITH_STATUS, status = the @status ivar, no message
//	SignalException     -> EXITING_WITH_SIGNAL, sig = the @signo ivar; a message
//	                       ONLY for SIGSEGV or for a SUBCLASS of SignalException
//	                       (`!rb_obj_is_instance_of(errinfo, rb_eSignal)`), which
//	                       is why an uncaught Interrupt prints and an uncaught
//	                       bare SignalException does not
//	anything else       -> EXITING_WITH_STATUS | EXITING_WITH_MESSAGE, status 1
//
// rb_ec_cleanup then returns Status as main()'s exit code, and — last of all,
// after every finalizer — calls ruby_default_signal(Signal) when a signal was
// named, which restores SIG_DFL and re-raises it so the process really dies BY
// the signal and a shell reports 128+signo with WIFSIGNALED set.
type ExitDisposition struct {
	Status  int  // the process exit status
	Signal  int  // the signal to die by, or 0
	Message bool // print the exception MRI-style before exiting
}

// ExitingSplit classifies an error that propagated out of Run, reporting false
// when it is not a Ruby exception at all (a parse, compile or host IO error),
// which the caller reports and exits 1 for as before.
//
// This is the whole of issue #676's front-end half: the VM already raised the
// right SystemExit with the right @status, and nothing translated it into the
// process's exit code — so `rbgo -e 'exit 3'` exited 0. It is also the terminal
// half of #691: an uncaught SignalException must leave the process dead by its
// signal, not exited 0 or 1.
func (vm *VM) ExitingSplit(err error) (ExitDisposition, bool) {
	rerr, ok := err.(RubyError)
	if !ok {
		return ExitDisposition{}, false
	}
	switch {
	case vm.classIsA(rerr.Class, "SystemExit"):
		return ExitDisposition{Status: clampInt(vm.exitStatusOf(rerr.Obj))}, true
	case vm.classIsA(rerr.Class, "SignalException"):
		signo := clampInt(vm.signoOf(rerr.Obj))
		// A signal number of 0 is Signal.trap(:EXIT)'s slot and cannot kill
		// anything; treat it as a plain failure rather than re-raising signal 0,
		// which kill(2) defines as a liveness probe.
		if signo == 0 {
			return ExitDisposition{Status: 1, Message: true}, true
		}
		segv, isSegv := signalNumberOf("SEGV")
		return ExitDisposition{
			Signal:  signo,
			Status:  128 + signo, // the status to fall back to if the re-raise cannot run
			Message: (isSegv && signo == segv) || rerr.Class != "SignalException",
		}, true
	default:
		return ExitDisposition{Status: 1, Message: true}, true
	}
}

// classIsA reports whether the named class is name or a descendant of it, the
// rb_obj_is_kind_of test exiting_split applies. An unknown class name can only
// match itself, which keeps a raise() from a native method (which carries a name
// rather than an object) classifiable.
func (vm *VM) classIsA(className, ancestor string) bool {
	c, ok := vm.consts[className].(*RClass)
	if !ok {
		return className == ancestor
	}
	for ; c != nil; c = c.super {
		if c.name == ancestor {
			return true
		}
	}
	return false
}

// exitStatusOf reads SystemExit#status off the exception object (eval_error.c
// sysexit_status, which is rb_ivar_get(exc, id_status)). A SystemExit raised
// through raise() rather than Kernel#exit has no object, and MRI's
// SystemExit.new defaults @status to 0.
func (vm *VM) exitStatusOf(exc object.Value) int64 {
	if exc == nil {
		return 0
	}
	if s, ok := getIvar(exc, "@status").(object.Integer); ok {
		return int64(s)
	}
	return 0
}

// signoOf reads SignalException#signo off the exception object
// (rb_ivar_get(errinfo, id_signo)).
func (vm *VM) signoOf(exc object.Value) int64 {
	if exc == nil {
		return 0
	}
	if s, ok := getIvar(exc, "@signo").(object.Integer); ok {
		return int64(s)
	}
	return 0
}

// raiseSystemExitImmediate is raiseSystemExit for Kernel#exit! / Process.exit!,
// which process.c rb_f_exit_bang implements as _exit(2): the status still travels
// on a SystemExit (so it is rescuable and reportable the same way), but no
// at_exit handler runs. MRI also skips `ensure` blocks, which needs an unwinding
// path the exception machinery does not have here; that remainder is recorded
// rather than pretended away.
func (vm *VM) raiseSystemExitImmediate(status int64, message string) object.Value {
	vm.exitImmediate = true
	return vm.raiseSystemExit(status, message)
}

// TerminalExit reports the SystemExit that ended the run, if one did. Run
// returns no error for a SystemExit — a program that calls exit is terminating,
// not crashing, and an embedded host must not see a failure — but the @status it
// carries IS the process's exit code, so a host that owns a process asks for it
// here. It is MRI's ec->errinfo as rb_ec_cleanup finds it after rb_ec_teardown:
// an at_exit handler that itself calls exit overwrites the status, which is why
// this is read AFTER Run returns rather than captured at the raise site.
func (vm *VM) TerminalExit() (error, bool) {
	if vm.terminalExit == nil {
		return nil, false
	}
	return *vm.terminalExit, true
}
