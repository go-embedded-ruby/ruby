// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"strings"

	"github.com/go-embedded-ruby/ruby/internal/bytecode"
	"github.com/go-embedded-ruby/ruby/internal/object"
)

// The compiler encodes an anonymous / forwarded rest, keyword-rest and block
// parameter with these sentinel names (a real Ruby local can never spell them),
// which the reflection surface renders back as MRI's :* / :** / :& glyphs. They
// mirror the (unexported) constants in the compiler package; keep them in sync.
const (
	fwdRestSentinel  = "...rest"
	fwdKwSentinel    = "...kw"
	fwdBlockSentinel = "...blk"
)

// registerMethodReflect2 installs the remaining Method / UnboundMethod
// reflection surface — #parameters, #source_location, #super_method,
// #original_name, #to_s/#inspect — plus Object#public_method and
// Object#singleton_method. It runs after registerMethod and registerReflection,
// so both classes already exist. Behaviour matches MRI 4.0.
func (vm *VM) registerMethodReflect2() {
	cUnbound := vm.consts["UnboundMethod"].(*RClass)

	// #parameters.
	vm.cMethod.define("parameters", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return methodParameters(self.(*BoundMethod).m)
	})
	cUnbound.define("parameters", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return methodParameters(self.(*UnboundMethod).m)
	})

	// #source_location.
	vm.cMethod.define("source_location", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return methodSourceLocation(self.(*BoundMethod).m)
	})
	cUnbound.define("source_location", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return methodSourceLocation(self.(*UnboundMethod).m)
	})

	// #original_name.
	vm.cMethod.define("original_name", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.Symbol(methodOriginalName(self.(*BoundMethod).m))
	})
	cUnbound.define("original_name", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.Symbol(methodOriginalName(self.(*UnboundMethod).m))
	})

	// #super_method. The super search follows the method's ORIGINAL name — an
	// alias (alias_method :meow, :derp) reaches super along the definition it
	// copied, not its alias name — so `super` from an aliased or a
	// visibility-changed inherited method finds the same ancestor MRI's `super`
	// would (see methodOriginalName).
	vm.cMethod.define("super_method", func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		b := self.(*BoundMethod)
		sm := vm.superMethodAfter(vm.dispatchAncestors(b.recv), b.m.owner, methodOriginalName(b.m))
		if sm == nil {
			return object.NilV
		}
		return vm.newBoundMethod(b.recv, b.name, sm)
	})
	cUnbound.define("super_method", func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		u := self.(*UnboundMethod)
		// Walk the ancestors of the class the UnboundMethod was extracted from
		// (u.origin), not those of its defining module: a module owner's own
		// ancestor list stops at the module, so a `super` that must cross into
		// another module included in the same class (module B's derp calling into
		// module A's derp, both included in class C) would otherwise be lost.
		sm := vm.superMethodAfter(vm.ancestors(u.origin), u.owner, methodOriginalName(u.m))
		if sm == nil {
			return object.NilV
		}
		return &UnboundMethod{name: u.name, owner: sm.owner, m: sm, vm: vm, origin: u.origin}
	})

	// #to_s and its alias #inspect (a shared record, so
	// Method.instance_method(:inspect) == Method.instance_method(:to_s), as MRI).
	toS := func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.NewString(self.ToS())
	}
	vm.cMethod.define("to_s", toS)
	defineBuiltinSecondName(vm.cMethod, "inspect", "to_s")
	cUnbound.define("to_s", toS)
	defineBuiltinSecondName(cUnbound, "inspect", "to_s")

	// Object#public_method: like #method, but a private or protected target
	// raises NameError instead of returning a callable Method.
	//
	// The NameError is MRI's rb_print_undef / rb_print_inaccessible on the
	// receiver's CLASS_OF (proc.c mnew_internal): its #receiver is that class —
	// the singleton class when there is one, so a class receiver reports
	// #<Class:Foo> — and the message names the class with its visibility.
	vm.cObject.define("public_method", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		name := nameArg(args[0])
		m := vm.resolveMethod(self, name)
		if m == nil {
			klass := vm.classOfForNameError(self)
			return vm.raiseNameError("undefined method '"+name+"' for class '"+vm.nameErrMesgRecv(klass)+"'", name, klass)
		}
		if vis := vm.sendVisibilityOf(self, name, m); vis != visPublic {
			kind := "private"
			if vis == visProtected {
				kind = "protected"
			}
			klass := vm.classOfForNameError(self)
			return vm.raiseNameError("method '"+name+"' for class '"+vm.nameErrMesgRecv(klass)+"' is "+kind, name, klass)
		}
		return vm.newBoundMethod(self, name, m)
	})

	// Object#singleton_method: resolves only the receiver's own singleton methods
	// (an object's singleton class, or a class/module's own class methods) — never
	// an ordinary instance method — raising NameError otherwise.
	vm.cObject.define("singleton_method", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		name := nameArg(args[0])
		m := vm.singletonOnlyMethod(self, name)
		if m == nil || m.undefined {
			// rb_obj_singleton_method (proc.c v4.0.9:2362): the message names the
			// receiver itself, not its class, and #name / #receiver are set.
			return vm.raiseNameError("undefined singleton method '"+name+"' for '"+vm.nameErrMesgRecv(self)+"'", name, self)
		}
		return vm.newBoundMethod(self, name, m)
	})
}

// nameErrMesgRecv renders the receiver the way a NameError message's '%2$s'
// does in MRI (name_err_mesg_to_str, error.c v4.0.10:2633-2655): nil, true and
// false as themselves; a class or module by its #name when that is a String;
// anything else -- an anonymous class included -- by #inspect, whose result
// goes through #to_s (an #inspect answering 42 reads '42'). When #inspect
// raises, rb_protect swallows it and rb_any_to_s answers: "#<Weird:0x...>".
func (vm *VM) nameErrMesgRecv(v object.Value) (s string) {
	switch t := v.(type) {
	case object.Nil:
		return "nil"
	case object.Bool:
		if bool(t) {
			return "true"
		}
		return "false"
	}
	defer func() {
		if r := recover(); r != nil {
			if _, isRE := r.(RubyError); !isRE {
				panic(r)
			}
			s = vm.objectIdentityRepr(v) // rb_any_to_s: "#<Class:0x...>" for a class too
		}
	}()
	if c, ok := v.(*RClass); ok {
		if n, ok := vm.send(c, "name", nil, nil).(*object.String); ok {
			return n.Str()
		}
	}
	return vm.objAsString(vm.send(v, "inspect", nil, nil))
}

// classOfForNameError is MRI's CLASS_OF(obj) as rb_print_undef receives it: the
// singleton class when the value has one (always, for a class or module, whose
// metaclass MRI creates with it), otherwise the value's class.
func (vm *VM) classOfForNameError(v object.Value) *RClass {
	if c, ok := v.(*RClass); ok {
		return c.metaClass()
	}
	if sc := vm.objSingleton(v); sc != nil {
		return sc
	}
	return vm.classOf(v)
}

// singletonOnlyMethod resolves name among recv's singleton methods only: the
// methods on an object's singleton class (and modules mixed into it), or a
// class/module's own class methods. Returns nil when name is not a singleton
// method (e.g. it is only an ordinary instance method, or absent).
func (vm *VM) singletonOnlyMethod(recv object.Value, name string) *Method {
	if cls, ok := recv.(*RClass); ok {
		if m, ok := cls.smethods[name]; ok {
			return m
		}
	}
	if sc := vm.objSingleton(recv); sc != nil {
		return lookupOwnOrIncluded(sc, name)
	}
	return nil
}

// dispatchAncestors returns the ancestor list a method call on recv walks: recv's
// singleton class chain when it has one (so `extend`ed modules are included),
// otherwise its class chain.
func (vm *VM) dispatchAncestors(recv object.Value) []*RClass {
	if sc := vm.objSingleton(recv); sc != nil {
		return vm.ancestors(sc)
	}
	return vm.ancestors(vm.classOf(recv))
}

// superMethodAfter finds the method named name that a `super` from owner would
// reach: the first definition of name among the ancestors that follow owner in
// chain. It returns nil when owner is not in the chain, when nothing above it
// defines name, or when the next definition is an `undef` tombstone.
func (vm *VM) superMethodAfter(chain []*RClass, owner *RClass, name string) *Method {
	i := -1
	for idx, c := range chain {
		if c == owner {
			i = idx
			break
		}
	}
	if i < 0 {
		return nil
	}
	for _, c := range chain[i+1:] {
		if m := lookupOwnOrIncluded(c, name); m != nil {
			if m.undefined {
				return nil
			}
			return m
		}
	}
	return nil
}

// methodOriginalName reports the name a method was originally defined with. A
// define_method transplant of a native body records it explicitly (origName); an
// iseq-backed method — including one reached through `alias`, which shares the
// iseq — recovers it from the iseq's name; anything else is its own name.
func methodOriginalName(m *Method) string {
	if m.origName != "" {
		return m.origName
	}
	if m.iseq != nil {
		return m.iseq.Name
	}
	return m.name
}

// methodSourceLocation returns [file, line] for where a method was defined, or
// nil when the source is unknown (a native method, or an iseq compiled without a
// source file such as the prelude).
//
// It is iseq_location (proc.c ruby_4_0:1515-1531), reached from
// method_def_location for every Ruby-level definition type: the pair is
// (rb_iseq_path, location.first_lineno) — the line the DEFINING construct sits
// on, not the line the frame has reached. rbgo's ISeq carries that as FirstLine,
// which Proc#source_location already read; this reported a constant 0 instead,
// so every Method and UnboundMethod placed itself on line 0 of the right file.
func methodSourceLocation(m *Method) object.Value {
	is := methodISeq(m)
	if is == nil || is.File == "" {
		return object.NilV
	}
	return object.NewArray(object.NewString(is.File), object.IntValue(int64(is.FirstLine)))
}

// methodParameters builds a method's MRI #parameters array: each entry is
// [kind, name] (or a bare [kind] for a native method or a **nil marker). A
// method reports its required positionals as :req (Proc#parameters shares the
// same builder but may report them as :opt — see buildParamsList).
func methodParameters(m *Method) object.Value {
	// attr_reader/attr_writer accessors are native, so they would otherwise report
	// a native method's default [[:rest]]; MRI reports a reader as taking no
	// arguments and a writer as one required (anonymous) value.
	switch m.attrKind {
	case attrReaderMethod:
		return object.NewArray()
	case attrWriterMethod:
		return object.NewArray(object.NewArray(object.Symbol("req")))
	}
	if is := methodISeq(m); is == nil {
		// A native: MRI has no parameter names for a cfunc either, and answers
		// rb_unnamed_parameters(arity) — the arity being the declared argc
		// (method_def_parameters falls through to it for VM_METHOD_TYPE_CFUNC,
		// proc.c r4:3237-3277). So #parameters is a RENDERING of #arity here, not a
		// second opinion about the method, and the two cannot disagree.
		return unnamedParameters(methodArity(m))
	}
	return object.NewArray(buildParamsList(methodISeq(m), "req")...)
}

// unnamedParameters builds the parameter list MRI reports for a callable with no
// names to report — a cfunc method or a Go-backed Proc: exactly
// rb_unnamed_parameters (proc.c r4:1556-1572). A non-negative arity gives that
// many bare [:req] entries; a negative one gives ~arity (= -arity-1) of them
// followed by a single [:rest]. So 0 is [], 1 is [[:req]], -1 is [[:rest]] — the
// answer every native used to give — and -2 is [[:req], [:rest]].
func unnamedParameters(arity int) object.Value {
	n := arity
	if arity < 0 {
		n = ^arity
	}
	out := make([]object.Value, 0, n+1)
	for i := 0; i < n; i++ {
		out = append(out, object.NewArray(object.Symbol("req")))
	}
	if arity < 0 {
		out = append(out, object.NewArray(object.Symbol("rest")))
	}
	return object.NewArray(out...)
}

// buildParamsList builds the MRI #parameters descriptor list shared by
// Method#parameters and Proc#parameters. reqKind selects the symbol used for a
// required positional (:req for a method or a lambda, :opt for a non-lambda
// proc, which never enforces its positionals). The positional shape — leading
// required, optionals, a *rest, then the POST required — is read from the iseq,
// followed by the keyword, keyword-rest and block parameters.
//
// is must be non-nil. An ISeq-less callable — a native method or a Go-backed
// Proc — does not come here at all: MRI answers it with rb_unnamed_parameters
// over its arity, which unnamedParameters does at each call site. This function
// used to carry a nil arm returning a flat [[:rest]], which WAS the whole of
// #parameters for a native before #714 and is now unreachable.
//
// The post run is the one rb_iseq_parameters walks last among the positionals,
// [post_start, post_start+post_num), emitting :req for each (iseq.c
// v3_4_0:3629-3641). It exists WITHOUT a splat too — `def m(a=1, b)` has
// lead_num 0, opt_num 1, post_num 1 — which is what iseqPostStart reports and
// what this loop used to miss: it treated everything after the leading required
// run as optional unless a splat separated it, so `def m(a=1, b)` answered
// [[:opt, :a], [:opt, :b]] where MRI answers [[:opt, :a], [:req, :b]].
func buildParamsList(is *bytecode.ISeq, reqKind string) []object.Value {
	var out []object.Value
	postStart := iseqPostStart(is)
	for i, name := range is.Params {
		switch {
		case i == is.SplatIndex:
			out = append(out, paramPair("rest", displayAnon(name, fwdRestSentinel, "*")))
		case i < is.NumRequired || i >= postStart:
			out = append(out, positionalParam(reqKind, name))
		default:
			out = append(out, positionalParam("opt", name))
		}
	}
	for i, kn := range is.KwNames {
		if is.KwRequired[i] {
			out = append(out, paramPair("keyreq", kn))
		} else {
			out = append(out, paramPair("key", kn))
		}
	}
	if is.KwRestSlot >= 0 {
		if name := localName(is, is.KwRestSlot); name == "nil" {
			out = append(out, object.NewArray(object.Symbol("nokey")))
		} else {
			out = append(out, paramPair("keyrest", displayAnon(name, fwdKwSentinel, "**")))
		}
	}
	if is.BlockSlot >= 0 {
		out = append(out, paramPair("block", displayAnon(localName(is, is.BlockSlot), fwdBlockSentinel, "&")))
	}
	return out
}

// positionalParam builds a positional parameter descriptor. A destructuring
// parameter (`(a, b)`) has no top-level name, so MRI reports it as a bare
// [kind]; a plain parameter reports [kind, name].
func positionalParam(kind, name string) object.Value {
	if name == "" || strings.HasPrefix(name, "(") {
		return object.NewArray(object.Symbol(kind))
	}
	return paramPair(kind, name)
}

// paramPair builds a [kind, name] parameter descriptor.
func paramPair(kind, name string) object.Value {
	return object.NewArray(object.Symbol(kind), object.Symbol(name))
}

// displayAnon maps a parameter's stored name to the symbol MRI reports: the
// forwarding sentinel becomes the anonymous glyph (*, ** or &); a name already
// spelled as that glyph (a truly anonymous parameter) stays as-is; any real name
// is returned unchanged.
func displayAnon(name, sentinel, glyph string) string {
	if name == sentinel {
		return glyph
	}
	return name
}

// localName returns the local-variable name at the given slot, or "" when the
// iseq records no name there.
func localName(is *bytecode.ISeq, slot int) string {
	if slot >= 0 && slot < len(is.Locals) {
		return is.Locals[slot]
	}
	return ""
}

// formatCallableString renders a Method / UnboundMethod as MRI's
// #<Method: Recv(Owner)#name(params) file:line> form. kind is "Method" (recv is
// the bound receiver) or "UnboundMethod" (recv is nil, and only the owner is
// shown). A method defined on a per-object singleton class — whose owner has no
// name — is shown as `<receiver-inspect>.name`; otherwise the head is the
// receiver's class, with a "(Owner)" segment when the owner differs from it. The
// "(orig)" annotation appears only when the lookup name differs from the original
// name, and the location suffix only when the source file is known.
func (vm *VM) formatCallableString(kind string, recv object.Value, name string, m *Method) string {
	head, sep := m.owner.ToS(), "#" // UnboundMethod: the defining class/module, inspected
	if kind == "Method" {
		head, sep = vm.methodHead(recv, name, m)
	}
	disp := name
	if orig := methodOriginalName(m); orig != name {
		disp = name + "(" + orig + ")"
	}
	s := "#<" + kind + ": " + head + sep + disp + formatParamList(m)
	if is := methodISeq(m); is != nil && is.File != "" {
		s += " " + is.File + ":0"
	}
	return s + ">"
}

// methodHead renders the "receiver#owner" (or "receiver.owner") portion of a
// bound Method's #<Method: …> form, and the separator (# or .) that follows it,
// matching MRI. A class/module receiver is shown through its metaclass:
//   - a genuine class method (def self.m — reached through the singleton-method
//     table) reads as `Recv.m`, with `(Owner)` when inherited: `Child(Parent).m`;
//   - any other method reaching the class object (an included/extended module
//     method such as Module#include, a Kernel method) reads as
//     `#<Class:Recv>(Owner)#m`.
//
// An ordinary object shows its class, with `(Owner)` when the method is defined
// in an ancestor; a per-object singleton method (def obj.m) shows the receiver's
// own inspect with a `.` separator.
func (vm *VM) methodHead(recv object.Value, name string, m *Method) (head, sep string) {
	owner := m.owner
	if cls, ok := recv.(*RClass); ok {
		if sm := lookupOwnClassMethod(cls, name); sm == m {
			head = cls.ToS()
			if owner != cls {
				head += "(" + owner.ToS() + ")"
			}
			return head, "."
		}
		return "#<Class:" + cls.ToS() + ">(" + owner.ToS() + ")", "#"
	}
	if owner.isSingleton && owner.metaOf == nil {
		// A per-object singleton method (def obj.m): head is the receiver's inspect.
		return vm.send(recv, "inspect", nil, nil).ToS(), "."
	}
	recvClass := vm.classOf(recv)
	if recvClass == owner {
		return recvClass.ToS(), "#"
	}
	return recvClass.ToS() + "(" + owner.ToS() + ")", "#"
}

// lookupOwnClassMethod resolves name among the genuine class (singleton) methods
// defined with `def self.name` — the smethods tables walked up the super chain —
// but NOT modules mixed into a metaclass via extend. It distinguishes, for
// #<Method: …> rendering, a real class method (shown as `Recv.name`) from a
// module method that merely reaches the class object (shown through its
// metaclass as `#<Class:Recv>(Owner)#name`).
func lookupOwnClassMethod(c *RClass, name string) *Method {
	for ; c != nil; c = c.super {
		if m, ok := c.smethods[name]; ok {
			return m
		}
	}
	return nil
}

// formatParamList renders a method's parameters as MRI's #<Method: …> signature
// fragment, e.g. "(a, b=..., *c, d, e:, f: ..., **g, &blk)". A native method,
// whose parameters are unknown, renders as "(*)".
func formatParamList(m *Method) string {
	is := methodISeq(m)
	if is == nil {
		// MRI builds this fragment by WALKING rb_method_parameters(method)
		// (method_inspect, proc.c r4:3418-3470), rendering a nameless [:req] as "_"
		// and a nameless [:rest] as "*". For a native that list is
		// unnamedParameters(arity), so the signature follows the declared argc for
		// free: arity 0 renders "()", 1 "(_)", 2 "(_, _)" and -1 "(*)".
		return formatUnnamedParams(methodArity(m))
	}
	var toks []string
	for i, name := range is.Params {
		switch {
		case i == is.SplatIndex:
			toks = append(toks, "*"+dropGlyph(displayAnon(name, fwdRestSentinel, "*"), "*"))
		case i < is.NumRequired || (is.SplatIndex >= 0 && i > is.SplatIndex):
			toks = append(toks, name)
		default:
			toks = append(toks, name+"=...")
		}
	}
	for i, kn := range is.KwNames {
		if is.KwRequired[i] {
			toks = append(toks, kn+":")
		} else {
			toks = append(toks, kn+": ...")
		}
	}
	if is.KwRestSlot >= 0 {
		if name := localName(is, is.KwRestSlot); name == "nil" {
			toks = append(toks, "**nil")
		} else {
			toks = append(toks, "**"+dropGlyph(displayAnon(name, fwdKwSentinel, "**"), "**"))
		}
	}
	if is.BlockSlot >= 0 {
		toks = append(toks, "&"+dropGlyph(displayAnon(localName(is, is.BlockSlot), fwdBlockSentinel, "&"), "&"))
	}
	return "(" + joinComma(toks) + ")"
}

// dropGlyph removes a leading anonymous glyph so an anonymous *, ** or & renders
// as just the sigil (e.g. "*" not "**"): when name equals the glyph it is a
// truly anonymous parameter and contributes no trailing name.
func dropGlyph(name, glyph string) string {
	if name == glyph {
		return ""
	}
	return name
}

// joinComma joins tokens with ", " (a small dependency-free strings.Join).
func joinComma(toks []string) string {
	out := ""
	for i, t := range toks {
		if i > 0 {
			out += ", "
		}
		out += t
	}
	return out
}

// formatUnnamedParams renders the #<Method: …> signature fragment for a callable
// whose parameters are unnamed, matching what MRI's method_inspect prints when it
// walks an rb_unnamed_parameters list: a nameless :req becomes "_" and a nameless
// :rest becomes the bare "*" (proc.c r4:3449-3460).
func formatUnnamedParams(arity int) string {
	n := arity
	if arity < 0 {
		n = ^arity
	}
	toks := make([]string, 0, n+1)
	for i := 0; i < n; i++ {
		toks = append(toks, "_")
	}
	if arity < 0 {
		toks = append(toks, "*")
	}
	return "(" + joinComma(toks) + ")"
}
