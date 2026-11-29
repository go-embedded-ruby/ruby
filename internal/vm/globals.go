package vm

import (
	"os"
	"strings"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// mriPredefinedGvars is the set of global names the INTERPRETER defines, each
// of which therefore has a real getter and never reports itself uninitialised.
// gvarGet consults it, and it says something about MRI, not about this VM: nine
// of these names (`$;`, `$\`, `$,`, `$.`, `$_`, `$?`, `$FILENAME`, `$-F`, `$-i`)
// are not modelled here and read as nil, and that gap is a separate, older
// divergence. Conflating the two would turn a warning about a PROGRAM's variable
// into a report about this VM's coverage.
//
// ⛔ The list is measured, not remembered. An earlier draft of the warning was
// built from the names I could recall and it jabbered at every one of those
// nine, because "rbgo falls through to the user-global path" and "MRI has no
// getter" are different statements and only the second one licenses a warning.
// The enumeration is `global_variables` taken from the reference interpreter at
// startup (the installed /usr/bin/ruby, 2.6.10), minus `$SAFE`, `$KCODE` and
// `$-K`, which Ruby 3.0 removed, and minus the two names the probe script
// itself mentioned — `global_variables` lists every entry the parser CREATED,
// so merely naming a variable puts it in the answer.
//
// Reading the set from an interpreter older than the 4.0.10 we target is sound in
// this one direction, which is why it is allowed to stand: a name listed here
// that 4.0 has since dropped only costs a warning we do not print, while a name
// MISSING here costs a warning MRI never prints. The error that matters is the
// second one, and an over-complete list cannot make it.
var mriPredefinedGvars = map[string]bool{
	"$!": true, "$\"": true, "$$": true, "$&": true, "$'": true,
	"$*": true, "$+": true, "$,": true, "$-0": true, "$-F": true,
	"$-I": true, "$-W": true, "$-a": true, "$-d": true, "$-i": true,
	"$-l": true, "$-p": true, "$-v": true, "$-w": true, "$.": true,
	"$/": true, "$0": true, "$:": true, "$;": true, "$<": true,
	"$=": true, "$>": true, "$?": true, "$@": true, "$DEBUG": true,
	"$FILENAME": true, "$LOADED_FEATURES": true, "$LOAD_PATH": true,
	"$PROGRAM_NAME": true, "$VERBOSE": true, "$\\": true, "$_": true,
	"$`": true, "$stderr": true, "$stdin": true, "$stdout": true,
	"$~": true,
}

// englishAlias maps the English library's readable global names to the cryptic
// special they alias (require "English"). The aliases are always recognised:
// reading one resolves the underlying special, so $ERROR_INFO and $! name the
// same value. Only names whose target the VM actually models are listed; the
// I/O-formatting specials ($/, $\, $;, …) are not modelled, so their English
// names are left to fall through to the ordinary user-global path (nil until
// set), which matches reading the unset cryptic form.
var englishAlias = map[string]string{
	"$ERROR_INFO":      "$!",
	"$ERROR_POSITION":  "$@",
	"$PROGRAM_NAME":    "$0",
	"$PID":             "$$",
	"$PROCESS_ID":      "$$",
	"$LAST_MATCH_INFO": "$~",
	"$MATCH":           "$&",
	"$PREMATCH":        "$`",
	"$POSTMATCH":       "$'",
}

// gvarStorageAlias maps the alternative spellings MRI binds to ONE storage slot
// onto that slot's canonical name, for reads and writes alike. MRI reaches the
// same effect three different ways — a second rb_define_hooked_variable over the
// same C global ($-0 over rb_rs in io.c v3_4_0, $-F over rb_fs in string.c), an
// explicit rb_alias_variable ($-I for $: in load.c), and a pair of virtual
// variables sharing one getter/setter ($-v/$-w with $VERBOSE and $-d with $DEBUG
// in ruby.c ruby_prog_init, $> with $stdout in io.c) — but what a program can
// observe is identical: a write through either spelling is visible through both.
var gvarStorageAlias = map[string]string{
	"$-0": "$/",
	"$-F": "$;",
	"$:":  "$LOAD_PATH",
	"$-I": "$LOAD_PATH",
	`$"`:  "$LOADED_FEATURES",
	"$-v": "$VERBOSE",
	"$-w": "$VERBOSE",
	"$-d": "$DEBUG",
	"$>":  "$stdout",
}

// readOnlyGvars lists the globals whose assignment raises NameError rather than
// storing. MRI installs rb_gvar_readonly_setter for each of them, either through
// rb_define_readonly_variable, through an explicit setter argument, or — for the
// virtual variables — by passing a NULL setter, which variable.c v3_4_0
// rb_define_hooked_variable turns into rb_gvar_readonly_setter ("if (!setter)
// setter = rb_gvar_readonly_setter"). The message is that setter's:
// rb_name_error(id, "%"PRIsVALUE" is a read-only variable", QUOTE_ID(id)), which
// names the spelling written through, not the slot behind it.
//
// Sources, all at ruby/ruby v3_4_0: eval.c Init_eval ($!); re.c Init_Regexp
// ($&, $`, $', $+); load.c Init_load ($: / $LOAD_PATH / $-I, $" /
// $LOADED_FEATURES); io.c Init_IO ($<, $FILENAME, $*); process.c Init_process
// ($?); ruby.c ruby_prog_init ($-W) and rb_define_readonly_boolean ($-a, $-l,
// $-p).
var readOnlyGvars = map[string]bool{
	"$!":               true,
	"$&":               true,
	"$`":               true,
	"$'":               true,
	"$+":               true,
	"$:":               true,
	"$LOAD_PATH":       true,
	"$-I":              true,
	`$"`:               true,
	"$LOADED_FEATURES": true,
	"$<":               true,
	"$FILENAME":        true,
	"$*":               true,
	"$?":               true,
	"$-a":              true,
	"$-l":              true,
	"$-p":              true,
	"$-W":              true,
}

// canonicalGvar resolves a global's name to the slot that actually stores it:
// first the English library's readable aliases, then the spellings MRI binds to
// a shared slot. Both gvar (read) and setGVar (write) funnel through it, so the
// two sides cannot drift apart.
func canonicalGvar(name string) string {
	if target, ok := englishAlias[name]; ok {
		name = target
	}
	if target, ok := gvarStorageAlias[name]; ok {
		return target
	}
	return name
}

// specialGvar resolves the process/exception special globals and the English
// library's readable aliases for them. It returns (value, true) when it owns the
// name; otherwise the caller continues with match-data and user-global handling.
//
//   - $!  the most recently rescued exception (nil outside a rescue), mirroring
//     the VM's curExc that bare `raise` re-raises.
//   - $@  the rescued exception's backtrace, or nil outside a rescue — eval.c
//     v3_4_0 errat_getter, which is rb_get_backtrace(get_errinfo()).
//   - $0 / $PROGRAM_NAME  the running program's name. Assignable: a stored value
//     wins, otherwise the script path SetScriptPath recorded.
//   - $$  the OS process id.
//   - $VERBOSE / $DEBUG  the warning and debug levels, false until set —
//     ruby.c v3_4_0 gives both a virtual variable over a VM field that starts at
//     Qfalse, so an un-flagged interpreter reads false, NOT nil ($VERBOSE is nil
//     only under -W0).
//   - $-W  the warning level derived from $VERBOSE (nil→0, false→1, true→2),
//     ruby.c opt_W_getter.
//   - $-a / $-l / $-p  the command-line switch flags, false without the switch
//     (ruby.c rb_define_readonly_boolean).
//   - $=  removed in Ruby 1.9: reads as false and warns under the deprecated
//     category (re.c ignorecase_getter).
//
// English aliases ($ERROR_INFO, $MATCH, …) are rewritten to their target here so
// they resolve identically to the cryptic spelling.
func (vm *VM) specialGvar(name string) (object.Value, bool) {
	if target, ok := englishAlias[name]; ok {
		name = target
	}
	switch name {
	case "$!":
		if !object.IsNil(vm.curExc) {
			return vm.curExc, true
		}
		return object.NilV, true
	case "$@":
		if object.IsNil(vm.curExc) {
			return object.NilV, true
		}
		return vm.send(vm.curExc, "backtrace", nil, nil), true
	case "$0", "$PROGRAM_NAME":
		if v, set := vm.globals["$0"]; set {
			return v, true
		}
		return object.NewString(vm.scriptName), true
	case "$$":
		return object.IntValue(int64(os.Getpid())), true
	case "$/", "$-0":
		// io.c v3_4_0 Init_IO seeds the input record separator BEFORE hooking it
		// up, so an un-assigned $/ reads "\n", not nil:
		//     rb_default_rs = rb_fstring_lit("\n");
		//     rb_rs = rb_default_rs;
		//     rb_define_hooked_variable("$/",  &rb_rs, 0, deprecated_str_setter);
		//     rb_define_hooked_variable("$-0", &rb_rs, 0, deprecated_str_setter);
		// $-0 shares rb_rs, so both spellings read the same object until one is
		// assigned — which is why $-0.equal?($/) holds.
		if v, set := vm.globals["$/"]; set {
			return v, true
		}
		return defaultRecordSeparator, true
	case "$VERBOSE", "$-v", "$-w", "$DEBUG", "$-d":
		return vm.verboseSlot(canonicalGvar(name)), true
	case "$-W":
		switch v := vm.verboseSlot("$VERBOSE").(type) {
		case object.Bool:
			if bool(v) {
				return object.IntValue(2), true
			}
			return object.IntValue(1), true
		default:
			return object.IntValue(0), true
		}
	case "$-a", "$-l", "$-p":
		return object.Bool(false), true
	case "$=":
		vm.warnDeprecatedGvar("variable $= is no longer effective")
		return object.Bool(false), true
	}
	// $~, $&, $`, $' and $N fall through so the match-data resolver in gvar
	// handles them — englishAlias only rewrote the name to the cryptic form.
	return object.NilVal(), false
}

// defaultRecordSeparator is rb_default_rs: the one frozen US-ASCII "\n" every
// unassigned read of $/ and $-0 returns. It is a single object because MRI's two
// hooked variables share the rb_rs slot, so $/.equal?($-0) is true before either
// is written; it is frozen because rb_fstring_lit interns a frozen literal.
var defaultRecordSeparator = newFrozenUSASCII("\n")

// newFrozenUSASCII builds the frozen, US-ASCII String an rb_fstring_lit of an
// ASCII-only literal produces.
func newFrozenUSASCII(s string) *object.String {
	v := object.NewFrozenStringView(s)
	v.Enc = "US-ASCII"
	return v
}

// verboseSlot reads $VERBOSE / $DEBUG, defaulting an unset slot to false. MRI
// starts both at Qfalse (ruby.c: ruby_verbose and ruby_debug are only set to
// Qnil by -W0 / to Qtrue by -w), so a program that never assigns them still sees
// false — the distinction matters because rb_warn fires whenever $VERBOSE is
// non-nil, and nil is the one value that silences it.
func (vm *VM) verboseSlot(name string) object.Value {
	if v, set := vm.globals[name]; set {
		return v
	}
	return object.Bool(false)
}

// $VERBOSE has THREE states in MRI, not two, and the two warning families split
// on exactly that (error.c v3_4_0):
//
//	nil   (-W0)          every rb_warn and rb_warning is silent
//	false (the default)  rb_warn speaks, rb_warning stays quiet
//	true  (-w / -W2)     both speak
//
// verbose_setter (ruby.c v3_4_0) coerces anything truthy to Qtrue, so these are
// the only three values a slot can hold, and `$VERBOSE = 1` reads back as true.
//
// warnEnabled and warningEnabled are the ONLY two places that decide. Every gate
// in this VM asks one of them, because the defect they replace was a second
// representation of one value: four call sites read vm.globals["$VERBOSE"]
// straight out of the map, which is unset until a program assigns it, while every
// Ruby-level read went through verboseSlot and answered false. The gate read the
// representation nobody writes, so `$VERBOSE.nil?` agreed on both engines and no
// Ruby-level probe could see it. Reading the slot through verboseSlot here
// removes the second representation rather than seeding it, so a future `delete`
// or a fresh VM cannot re-open the same hole.
func (vm *VM) warnEnabled() bool {
	return !object.IsNil(vm.verboseSlot("$VERBOSE"))
}

// warningEnabled is rb_warning's stricter gate, `RTEST(ruby_verbose)`: only a
// TRUE $VERBOSE. It is what ruby/spec's `complain(verbose: true)` arranges.
func (vm *VM) warningEnabled() bool {
	return truthyValue(vm.verboseSlot("$VERBOSE"))
}

// warnDeprecatedGvar emits a special-variable deprecation warning through
// Warning.warn, but only while Warning[:deprecated] is enabled — error.c v3_4_0
// deprecation_warning_enabled() requires both a non-nil $VERBOSE and the
// category, and the category is off by default, so an ordinary run is silent.
func (vm *VM) warnDeprecatedGvar(msg string) {
	if !vm.warnEnabled() {
		return
	}
	w := vm.consts["Warning"]
	if w == nil || !vm.send(w, "[]", []object.Value{object.Symbol("deprecated")}, nil).Truthy() {
		return
	}
	vm.send(w, "warn", []object.Value{object.NewString("warning: " + msg + "\n")}, nil)
}

// warnDeprecated is error.c's rb_category_warn(RB_WARN_CATEGORY_DEPRECATED, …):
// the caller's file and line, then the message, carrying the :deprecated
// category, and emitted only when deprecation_warning_enabled() agrees.
//
// ⛔ THAT GATE IS TWO CONDITIONS, and only one of them is the obvious one.
// MRI requires a NON-NIL $VERBOSE *and* Warning[:deprecated]; measured on
// MRI 4.0.7, `$VERBOSE = nil` with the category on is silent, while
// `$VERBOSE = false` with the category on warns. Checking only the category —
// which is what `iterator?` did here until this function existed — makes rbgo
// speak where MRI says nothing, and `$VERBOSE = nil` is how a program asks for
// exactly that silence.
//
// The category is not decoration either: a `Warning.warn` override receives it
// as `category: :deprecated`, and a handler that filters on it saw nil from the
// old call site.
func (vm *VM) warnDeprecated(msg string) {
	if !vm.warnEnabled() {
		return
	}
	w := vm.consts["Warning"]
	if w == nil || !vm.send(w, "[]", []object.Value{object.SymVal("deprecated")}, nil).Truthy() {
		return
	}
	// warnUplevelPrefix already ends in "warning: " — it is the whole
	// "<file>:<line>: warning: " head MRI prints, not just the location.
	vm.warningWarn(object.NewString(vm.warnUplevelPrefix(0)+msg+"\n"), object.SymVal("deprecated"))
}

// gvarGet is variable.c's rb_gvar_get (variable.c:1052 at v4.0.9): the
// RUBY-LEVEL read of a global, which is gvar plus the warning MRI emits for a
// global nothing ever assigned. The getgvar instruction and the two AOT tiers
// that compile it are its only callers, and that split is upstream's own.
//
// rb_gvar_get resolves the name to an entry and calls that entry's getter. A
// name nobody has assigned gets rb_gvar_undef_getter installed for it
// (variable.c:649), and the whole body of that getter is
//
//	rb_warning("global variable '%"PRIsVALUE"' not initialized", QUOTE_ID(id));
//	return Qnil;
//
// so what is being reported is "never assigned", NOT "reads as nil": assigning
// replaces the getter, and `$x = nil; $x` is silent for good afterwards. It is
// rb_warning rather than rb_warn, so only a TRUE $VERBOSE prints it — which is
// why language/variables_spec.rb asks for it through `complain(verbose: true)`.
//
// ⛔ The internal reads must NOT come through here, and upstream's do not. This
// VM reads $_, $/ and $; with vm.gvar from print/gets/split and copies a value
// with it for `alias $new $old`; the C code those mirror touches
// rb_lastline_get, rb_rs and rb_fs directly instead of calling rb_gv_get, so
// none of them warns. Route one of them through gvarGet and every `puts` in a
// `ruby -w` run grows a warning about $_.
//
// ⛔ EVERY test here is behind `uninitialized`, and that ordering is the whole
// cost of the feature. The resolution happens exactly once, as `gvar` did before
// this existed, and a read that found a value returns through the same path it
// always did — so an ordinary `$stdout` or `$LOAD_PATH` read pays nothing for the
// warning, not even the one map lookup the $VERBOSE gate costs.
//
// The first draft asked the gate FIRST, which put `vm.globals["$VERBOSE"]` in
// front of every Ruby-level global read in the interpreter and in both AOT
// tiers. The comment it carried — "one map lookup and false in any ordinary
// run" — was true and beside the point: `getgvar` is a hot instruction, the
// lookup is unconditional, and nothing about it could be measured honestly on a
// machine the fleet keeps at load 16. Making the cost structurally zero is worth
// more than a benchmark of a cost that need not exist.
//
// Nothing is lost by deferring: `uninitialized` can only be true for a name that
// resolved to no special, no match-data slot and no entry in vm.globals, which
// is both rare and already an anomaly in the program being run.
func (vm *VM) gvarGet(name string) object.Value {
	v, uninitialized := vm.gvarResolve(name)
	if !uninitialized {
		return v
	}
	// ⛔ bytecode.ErrinfoCell ("#$!") is not a Ruby global, it is the cell the
	// begin/rescue compiler reads the pending exception through, and it is spelled
	// with a '#' precisely so no program can name it. vm.go's getgvar arm
	// intercepts it before reaching here; the two AOT tiers do NOT, so without
	// this line every compiled `rescue` would report an uninitialised global under
	// `ruby -w`. No Ruby global can start with '#', so the whole family is covered
	// rather than the one spelling that exists today.
	if strings.HasPrefix(name, "#") {
		return v
	}
	// A name the interpreter defines has a getter, so it is never uninitialised
	// however little of it this VM models. Measured: nine of the forty-two names
	// in the table reach this point — `$,` `$-F` `$-i` `$.` `$;` `$?` `$FILENAME`
	// `$\` `$_` — and they are exactly the nine this VM leaves on the ordinary
	// user-global path.
	//
	// The English library's aliases need no clause of their own, and that is an
	// invariant rather than a coincidence: englishAlias lists only names whose
	// target this VM models, so specialGvar or the match-data resolver answers
	// every one of them and none can arrive here. Probed: 0 of its 9 keys resolve
	// uninitialised. ⛔ Adding an alias whose target is NOT modelled would make it
	// warn — put it in the table above, or model the target.
	if mriPredefinedGvars[name] {
		return v
	}
	if vm.warningEnabled() {
		// QUOTE_ID quotes the id rb_gvar_get was CALLED with, so the message
		// names the spelling the program read, not a canonical slot.
		vm.rbWarningf("global variable '%s' not initialized", name)
	}
	return v
}

// setGVar stores a global, applying the checks MRI's setter for that name
// applies: a read-only variable raises NameError, the I/O-formatting specials
// take only a String (or, for $;, a Regexp), $. takes anything #to_int accepts,
// the standard streams must answer #write, $~ takes only a MatchData, and $@
// writes through to the rescued exception's backtrace. Anything else is a plain
// slot, stored under its canonical name so the aliased spellings agree.
func (vm *VM) setGVar(name string, v object.Value) {
	vm.storeGVar(name, v)
	// variable.c v3_4_0 rb_gvar_set_entry runs the entry's trace list after its
	// setter, so a hook sees the value the setter accepted and never runs at all
	// when the setter raised.
	vm.fireGvarTraces(name, v)
}

// storeGVar is setGVar without the Kernel#trace_var hooks: the checks and the
// store itself.
func (vm *VM) storeGVar(name string, v object.Value) {
	target := name
	if t, ok := englishAlias[name]; ok {
		target = t
	}
	if readOnlyGvars[target] {
		// Read-only-ness follows the alias, but the message names the spelling
		// assigned THROUGH — MRI's rb_gvar_readonly_setter quotes the id it was
		// called with, so `require "English"; $ERROR_INFO = nil` reports
		// "$ERROR_INFO is a read-only variable", not "$!".
		vm.raiseNameError(name+" is a read-only variable", name, nil) // MRI records none: #receiver raises ArgumentError
	}
	name = target
	switch name {
	case "$@":
		// eval.c v3_4_0 errat_setter: no rescued exception is an ArgumentError,
		// otherwise the value goes through Exception#set_backtrace, which applies
		// rb_check_backtrace's type rules.
		if object.IsNil(vm.curExc) {
			raise("ArgumentError", "$! not set")
		}
		vm.send(vm.curExc, "set_backtrace", []object.Value{v}, nil)
		return
	case "$~":
		// re.c v3_4_0 match_setter: Check_Type(val, T_MATCH) unless nil.
		if !object.IsNil(v) {
			if _, ok := v.(*MatchData); !ok {
				raise("TypeError", "wrong argument type %s (expected MatchData)", classNameOf(v))
			}
			vm.lastMatch = v
			return
		}
		vm.lastMatch = object.NilV
		return
	case "$/", "$-0":
		// ⛔ $/ and $-0 take a DIFFERENT setter from $\ and $, since 4.0, and
		// reading the four as one would carry the new freezing into two
		// variables MRI deliberately left alone (io.c v4.0.9 Init_IO):
		//     rb_define_hooked_variable("$,",   …, rb_deprecated_str_setter);
		//     rb_define_hooked_variable("$/",   …, deprecated_rs_setter);
		//     rb_define_hooked_variable("$-0",  …, deprecated_rs_setter);
		//     rb_define_hooked_variable("$\\",  …, rb_deprecated_str_setter);
		v = vm.checkRecordSepGvar(name, v)
	case `$\`, "$,":
		v = vm.checkStrGvar(name, v)
	case "$;", "$-F":
		v = vm.checkFieldSepGvar(name, v)
	case "$.":
		// io.c v3_4_0 argf_lineno_setter: NUM2INT, so a Float truncates and a
		// non-Integer goes through #to_int or raises TypeError.
		v = object.IntValue(vm.toIntCoerce(v))
	case "$stdout", "$stderr", "$>":
		vm.mustRespondToWrite(name, v)
	case "$VERBOSE", "$-v", "$-w":
		// ruby.c v3_4_0 verbose_setter: RTEST(val) ? Qtrue : val — a truthy value
		// becomes true, false stays false and nil stays nil (the silent level).
		if truthyValue(v) {
			v = object.Bool(true)
		}
	case "$0", "$PROGRAM_NAME":
		// ruby.c v3_4_0 set_arg0 → ruby_setproctitle, whose first act is
		// StringValue(val): a non-String that cannot be coerced is a TypeError.
		v = object.NewString(vm.coerceToString(v))
	}
	vm.globals[canonicalGvar(name)] = v
}

// checkStrGvar applies io.c v3_4_0 deprecated_str_setter to $/ $-0 $\ $,: the
// value must be nil or a String (rb_str_setter in string.c raises "value of $x
// must be String" for anything else, WITHOUT trying #to_str), and a non-nil
// assignment warns that the variable is deprecated.
func (vm *VM) checkStrGvar(name string, v object.Value) object.Value {
	if object.IsNil(v) {
		return object.NilV
	}
	if _, ok := stringTyped(v); !ok {
		raise("TypeError", "value of %s must be String", name)
	}
	vm.warnDeprecatedGvar("non-nil '" + name + "' is deprecated")
	// MRI's rb_str_setter stores what it was handed, subclass and all:
	// `$, = Class.new(String).new("x")` keeps that object, unfrozen. Only $/
	// and $-0 replace it, and they do it in checkRecordSepGvar.
	return v
}

// stringTyped is RB_TYPE_P(val, T_STRING): it reports whether v is a String,
// INCLUDING an instance of a String subclass — which rbgo represents as an
// RObject wrapping one, not as an *object.String. (regexp.go's stringLike is a
// different question: it coerces a Symbol too, and answers with the bytes.)
//
// ⛔ Every separator global refused `Class.new(String).new("x")` because the
// test here was `v.(*object.String)`, an exact-type assertion. MRI's are
// RB_TYPE_P(val, T_STRING) in rb_str_setter and rb_check_string_type in
// rb_fs_check, and BOTH are true for a subclass. Measured on MRI 4.0.7: $/,
// $-0, $,, $\ and $; all accept one, and only $/ and $-0 convert it.
func stringTyped(v object.Value) (*object.String, bool) {
	switch s := v.(type) {
	case *object.String:
		return s, true
	case *RObject:
		if b, ok := s.builtin.(*object.String); ok {
			return b, true
		}
	}
	return nil, false
}

// checkRecordSepGvar applies io.c v4.0.9 deprecated_rs_setter to $/ and $-0,
// which from Ruby 4.0 no longer store the object they were handed:
//
//	rb_deprecated_str_setter(val, id, &val);       // TypeError, and the warning
//	if (!NIL_P(val)) {
//	    if (rb_str_equal(val, rb_default_rs)) val = rb_default_rs;
//	    else                                  val = rb_str_frozen_bare_string(val);
//	}
//
// ⛔ THE EQUALITY BRANCH COMES FIRST, and it overrides the "a frozen bare String
// is kept" rule for the one value most likely to be assigned. A frozen, plain
// "\n" satisfies that rule word for word and is still NOT what gets stored:
//
//	$/ = "\n".dup.freeze
//	$/.equal?(that string)   # => false
//	$/.equal?($/ as it was)  # => true, the canonical separator
//
// Measured on ruby 4.0.7 before this was written. No example in ruby/spec
// reaches it — language/predefined_spec.rb uses "abc" throughout, which can only
// take the second branch — so the suite passes either way and the identity is
// wrong. Proposed upstream as ruby/spec#1410.
func (vm *VM) checkRecordSepGvar(name string, v object.Value) object.Value {
	v = vm.checkStrGvar(name, v)
	if object.IsNil(v) {
		return v
	}
	s, _ := stringTyped(v) // checkStrGvar has already refused anything else
	// rb_str_equal against a one-byte US-ASCII "\n": byte equality decides it.
	// Any ASCII-compatible encoding holding that single byte IS == "\n", and an
	// ASCII-incompatible one (UTF-16, UTF-32) cannot hold it in one byte at all,
	// so there is no case where the encodings would change the answer.
	if s.Str() == defaultRecordSeparator.Str() {
		return defaultRecordSeparator
	}
	return frozenBareString(v, s)
}

// frozenBareString is string.c v4.0.9 rb_str_frozen_bare_string:
//
//	if (BARE_STRING_P(orig) && OBJ_FROZEN_RAW(orig)) return orig;
//	return str_new_frozen(rb_cString, orig);
//
// where BARE_STRING_P (string.c:372) is `RBASIC_CLASS(str) == rb_cString &&
// !rb_shape_obj_has_ivars(str)`. "Bare" is therefore BOTH halves: the exact
// class, AND no instance variables. A String subclass carrying @ivar fails both
// and a frozen plain String passes both, which is precisely what the three
// examples in language/predefined_spec.rb distinguish.
//
// ⛔ BOTH HALVES ARE TESTED, and they are tested on DIFFERENT values. orig is
// what Ruby handed over — an *object.String, or an RObject wrapping one when
// the assignment came from a String subclass — and s is the String inside it.
// The class half is `orig` being an *object.String at all, because in rbgo a
// *object.String is class String by construction (classOf maps the Go type
// straight to vm.cString) while a subclass instance is an RObject. The ivar
// half is read from s.
//
// Until the subclass was accepted at all this function only ever saw the exact
// type, so the class half had nothing to test and was left out with a note
// saying so. The note outlived its reason: `checkStrGvar` now admits a
// subclass, and without the `orig` test the subclass instance would be
// returned AS IS — frozen or not, @ivar and all — which is the opposite of
// what predefined_spec.rb's "makes a new frozen String from the assigned
// String" asserts.
func frozenBareString(orig object.Value, s *object.String) *object.String {
	if bare, ok := orig.(*object.String); ok && bare.Frozen && genericIvarsOf(bare, false) == nil {
		return bare
	}
	out := object.NewString(s.Str())
	out.Enc = s.Enc
	out.Frozen = true
	return out
}

// checkFieldSepGvar applies string.c v3_4_0 rb_fs_setter to $; / $-F: nil, a
// String or a Regexp is taken as is, anything else is offered #to_str
// (rb_fs_check's rb_check_string_type) before the TypeError, and a non-nil
// assignment warns that the variable is deprecated.
func (vm *VM) checkFieldSepGvar(name string, v object.Value) object.Value {
	if object.IsNil(v) {
		return object.NilV
	}
	// ⛔ rb_check_string_type answers YES for a String subclass and hands the
	// object back unchanged, so `$; = Class.new(String).new("x")` keeps that
	// object in MRI. Testing only *object.String sent it down the #to_str path
	// instead, which a String subclass answers — so the assignment succeeded
	// and silently replaced the object with a plain String. A wrong answer is
	// worse here than the TypeError the other separators gave.
	if _, ok := stringTyped(v); !ok {
		switch v.(type) {
		case *Regexp:
		default:
			if vm.respondsToDynamic(v, "to_str") {
				if s, ok := vm.send(v, "to_str", nil, nil).(*object.String); ok {
					v = s
					break
				}
			}
			raise("TypeError", "value of %s must be String or Regexp", name)
		}
	}
	vm.warnDeprecatedGvar("non-nil '" + name + "' is deprecated")
	return v
}

// mustRespondToWrite applies io.c v3_4_0 must_respond_to, the check
// stdout_setter/stderr_setter run before rebinding a standard stream: the new
// value must answer #write, or the assignment is a TypeError naming the global,
// the method and the offending class.
func (vm *VM) mustRespondToWrite(name string, v object.Value) {
	if name == "$>" {
		name = "$stdout"
	}
	if !vm.respondsToDynamic(v, "write") {
		// rb_obj_class, not rb_obj_classname: nil reports as NilClass here.
		raise("TypeError", "%s must have write method, %s given", name, vm.classOf(v).name)
	}
}
