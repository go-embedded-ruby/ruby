// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"strings"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// Set is rbgo's Ruby Set. Like MRI's set.rb it is a thin shell over a Hash whose
// keys are the members (the value is always true); the backing object.Hash owns
// membership, the canonical key→member mapping, first-insertion order and the
// compare_by_identity flag, so there is no parallel store to keep in sync. Using
// object.Hash means members are keyed by the very #hash/#eql? semantics rbgo's
// Hash keys use — including content equality for Array/Hash/Set members and the
// CustomKeyHook path for objects that override #hash/#eql? — exactly as MRI's
// Hash-backed Set does.
//
// The bulk of the Ruby-observable Set API (algebra, predicates, higher-order
// methods, aliases, Enumerable mix-in, initialize/each_entry protocol) lives in
// the prelude, reopening `class Set` on top of the primitives registered here.
type Set struct {
	h         *object.Hash // member -> true, keyed by the member's #hash/#eql?
	iterating int          // >0 while an #each is in progress (structural-mod guard)
	// cls is the class this Set reports, so an instance of a Set SUBCLASS can
	// answer its own class. nil means Set itself, which keeps every existing
	// allocation correct without touching it.
	//
	// ⛔ WITHOUT THIS FIELD THE CLASS IS UNREPRESENTABLE, not merely discarded.
	// #903 blamed Set.new and Set.[] for ignoring their receiver; they do, and
	// that was not the cause — classOf had nowhere to read a class from and
	// answered vm.cSet for every *Set, so honouring the receiver in those two
	// constructors would have changed nothing observable.
	cls *RClass
	// frozen records Object#freeze. set.c keeps no flag of its own: the object's
	// FL_FREEZE bit is what rb_check_frozen reads at the top of every mutator.
	frozen bool
}

// checkFrozen is rb_check_frozen(set), which set.c calls before touching the
// table in every mutator, ahead of the iteration check.
func (s *Set) checkFrozen(vm *VM) {
	if s.frozen {
		vm.raiseFrozen(s)
	}
}

// checkIter raises the RuntimeError MRI raises when a Set is structurally
// modified while an #each over it is in progress.
func (s *Set) checkIter(what string) {
	if s.iterating > 0 {
		raise("RuntimeError", "can't %s during iteration", what)
	}
}

func (s *Set) ToS() string     { return s.repr() }
func (s *Set) Inspect() string { return s.repr() }
func (s *Set) Truthy() bool    { return true }

// repr renders MRI 4.0's "Set[1, 2, 3]" (empty: "Set[]"), members in insertion
// order each rendered with Ruby #inspect, with a cycle guard so a Set that
// (transitively) contains itself renders "Set[...]" instead of looping. (Ruby 4.0
// replaced the older "#<Set: {…}>" form with the "Set[…]" literal form.)
func (s *Set) repr() string { return s.reprWith(nil) }

// reprWith is repr with a VM to name an anonymous subclass and to inspect each
// member through Ruby. set_i_inspect (set.c, v4.0.10) prints the "Set[…]"
// literal form for Set itself only; an instance of a SUBCLASS keeps the
// pre-4.0 shape, "#<Foo: {1, 2}>", and its recursion marker is
// "#<Foo: {...}>". rbgo printed "Set[…]" for both.
func (s *Set) reprWith(vm *VM) string {
	open, close, recur := "Set[", "]", "Set[...]"
	if s.cls != nil && s.cls.name != "Set" {
		name := s.cls.ToS()
		if vm != nil {
			name = vm.classPath(s.cls)
		}
		open, close, recur = "#<"+name+": {", "}>", "#<"+name+": {...}>"
	}
	if !object.ReprEnter(s) {
		return recur
	}
	defer object.ReprLeave(s)
	var b strings.Builder
	b.WriteString(open)
	for i, k := range s.h.Keys {
		if i > 0 {
			b.WriteString(", ")
		}
		if vm != nil {
			b.WriteString(vm.inspectStr(k))
		} else {
			b.WriteString(k.Inspect())
		}
	}
	b.WriteString(close)
	return b.String()
}

// newSet builds an empty Ruby Set wrapper over a fresh content-keyed Hash. It is
// also the constructor other bindings (e.g. redis) use to surface a Ruby Set.
func newSet() *Set { return &Set{h: object.NewHash()} }

// setSubclassOf is the class a Set allocated on behalf of recv must report:
// nil when recv is Set itself (or is not a class at all), so every existing
// allocation keeps answering Set without carrying a pointer for it.
func setSubclassOf(vm *VM, recv object.Value) *RClass {
	cls, ok := recv.(*RClass)
	if !ok || cls == vm.cSet {
		return nil
	}
	return cls
}

// each calls fn for every member (a Ruby value) in insertion order, in a single
// pass over the backing Hash's key slice.
func (s *Set) each(fn func(object.Value)) {
	for _, k := range s.h.Keys {
		fn(k)
	}
}

// size returns the member count.
func (s *Set) size() int { return s.h.Len() }

// add inserts a Ruby value (idempotent), preserving first-insertion order.
func (s *Set) add(v object.Value) { s.h.Set(v, object.True) }

// delete removes a Ruby value (a no-op when absent).
func (s *Set) delete(v object.Value) { s.h.Delete(v) }

// has reports membership.
func (s *Set) has(v object.Value) bool { _, ok := s.h.Get(v); return ok }

// eq reports Set equality by members (ignoring the compare_by_identity flag,
// which the Ruby #== layer checks): same size and every member of s present in o.
// It backs the operator-level == fast path for two native Sets.
func (s *Set) eq(o *Set) bool {
	if s.size() != o.size() {
		return false
	}
	for _, k := range s.h.Keys {
		if !o.has(k) {
			return false
		}
	}
	return true
}

// toArray materialises the Set into a Ruby Array in insertion order.
func (s *Set) toArray() object.Value {
	out := make([]object.Value, len(s.h.Keys))
	copy(out, s.h.Keys)
	return object.NewArrayFromSlice(out)
}

// setKey marshals a Ruby value to a canonical comparable Go key for the Bag
// multiset and the Concurrent::Map / TSort bindings (Set itself now keys members
// through its backing Hash). A String keys by its byte content (distinct from a
// Symbol of the same name); the other immutable value types key by themselves;
// any other object keys by identity, exactly like a Hash key with default
// (non-content) semantics.
func setKey(v object.Value) any {
	switch x := v.(type) {
	case object.Integer:
		return x
	case object.Float:
		return x
	case object.Symbol:
		return x
	case object.Bool:
		return x
	case object.Nil:
		return x
	case *object.Bignum:
		return "bignum:" + x.I.String()
	case *object.String:
		return "str:" + string(x.Bytes())
	}
	return v
}

// registerSet installs the Set class, its constructor and the native primitives
// the prelude's `class Set` reopening builds the full API on top of.
func (vm *VM) registerSet() {
	vm.cSet = newClass("Set", vm.cObject)
	vm.consts["Set"] = vm.cSet

	// Set.new(enumerable=nil, &block): allocate an empty Set, then run the
	// (prelude, private) #initialize which seeds it via the each_entry/each
	// protocol and applies the block, exactly like MRI's Class#new.
	// ⛔ Both constructors read their RECEIVER, because they are inherited: a
	// subclass calling Set.new or Sub[…] arrives here with the subclass as the
	// receiver, and MRI allocates with rb_obj_class(self). setClassOf keeps the
	// nil-means-Set convention so `Set.new` itself allocates exactly as before.
	vm.cSet.smethods["new"] = &Method{name: "new", owner: vm.cSet,
		native: func(vm *VM, recv object.Value, args []object.Value, blk *Proc) object.Value {
			s := newSet()
			s.cls = setSubclassOf(vm, recv)
			vm.send(s, "initialize", args, blk)
			return s
		}}
	// Set[a, b, …] builds a Set from its arguments (MRI's Set.[]).
	vm.cSet.smethods["[]"] = &Method{name: "[]", owner: vm.cSet,
		native: func(vm *VM, recv object.Value, args []object.Value, _ *Proc) object.Value {
			s := newSet()
			s.cls = setSubclassOf(vm, recv)
			for _, a := range args {
				s.add(a)
			}
			return s
		}}

	d := func(name string, fn NativeFn) { vm.cSet.define(name, fn) }
	self := func(v object.Value) *Set { return v.(*Set) }

	d("add", func(vm *VM, v object.Value, args []object.Value, _ *Proc) object.Value {
		s := self(v)
		s.checkFrozen(vm)
		s.checkIter("add to set")
		s.add(args[0])
		return s
	})
	d("delete", func(vm *VM, v object.Value, args []object.Value, _ *Proc) object.Value {
		s := self(v)
		s.checkFrozen(vm)
		s.checkIter("delete from set")
		s.delete(args[0])
		return s
	})
	// __check_frozen lets a prelude mutator run rb_check_frozen before it looks
	// at the members, as set.c's query mutators (add?, delete?) and block
	// mutators (delete_if, keep_if) do; returns self.
	d("__check_frozen", func(vm *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		self(v).checkFrozen(vm)
		return v
	})
	d("include?", func(_ *VM, v object.Value, args []object.Value, _ *Proc) object.Value {
		return object.Bool(self(v).has(args[0]))
	})
	d("size", func(_ *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.IntValue(int64(self(v).size()))
	})
	d("clear", func(vm *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		s := self(v)
		s.checkFrozen(vm)
		s.checkIter("clear set")
		s.h.Clear()
		return s
	})
	d("to_a", func(_ *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		return self(v).toArray()
	})

	// __each yields every member in insertion order and returns self; the prelude
	// #each wraps it to return an Enumerator when called without a block.
	d("__each", func(vm *VM, v object.Value, _ []object.Value, blk *Proc) object.Value {
		s := self(v)
		s.iterating++
		defer func() { s.iterating-- }()
		s.each(func(m object.Value) { vm.callBlock(blk, []object.Value{m}) })
		return s
	})

	// compare_by_identity switches membership to object identity and rehashes the
	// existing members; returns self. compare_by_identity? reports the flag.
	d("compare_by_identity", func(vm *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		s := self(v)
		// set_i_compare_by_identity returns early when the flag is already set;
		// only the reset (set_reset_table_with_type) checks frozen.
		if s.h.Identity {
			return s
		}
		s.checkFrozen(vm)
		s.h.CompareByIdentity()
		return s
	})
	d("compare_by_identity?", func(_ *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.Bool(self(v).h.Identity)
	})

	// __replace_cbi(flag) empties the Set and sets its compare_by_identity flag to
	// flag, returning self. The prelude's #replace / #map! / #flatten! use it to
	// reset contents while controlling whether the identity flag is retained.
	d("__replace_cbi", func(vm *VM, v object.Value, args []object.Value, _ *Proc) object.Value {
		s := self(v)
		s.checkFrozen(vm)
		s.checkIter("modify set")
		s.h.Clear()
		s.h.Identity = args[0].Truthy()
		return s
	})

	// initialize_copy fills a copy's members from the original, which is the only
	// copy hook set.c defines (set_i_initialize_copy, Init_Set, v4.0.10): Set has
	// no dup or clone of its own. Object#dup / #clone allocate the copy (dupValue
	// keeps the class), carry the ivars, singleton and frozen state, and reach
	// this through initialize_dup / initialize_clone — so a subclass overriding
	// initialize_copy is honoured, as it is in MRI (#866). ReplaceWith carries the
	// insertion order and the compare_by_identity flag, as set_copy copies the
	// table with its type. Like set_i_initialize_copy, it skips a self-copy and
	// refuses to run during an iteration; it has no frozen check of its own.
	d("initialize_copy", func(vm *VM, v object.Value, args []object.Value, _ *Proc) object.Value {
		s := self(v)
		if args[0] == v {
			return v
		}
		if s.iterating > 0 {
			raise("RuntimeError", "cannot replace set during iteration")
		}
		// RSET_TABLE(other) goes through TypedData_Get_Struct, whose refusal
		// names the class and the data type's name, "set".
		orig, ok := args[0].(*Set)
		if !ok {
			raise("TypeError", "wrong argument type %s (expected set)", vm.classOf(args[0]).name)
		}
		s.h.ReplaceWith(orig.h)
		return v
	})
	vm.setInstanceVisibility(vm.cSet, "initialize_copy", visPrivate)

	d("to_s", func(vm *VM, v object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.NewString(self(v).reprWith(vm))
	})

	// Genuine built-in aliases share one Method record, so Set.instance_method of
	// each name compares equal to its original (as MRI models these aliases).
	aliasBuiltin(vm.cSet, "<<", "add")
	aliasBuiltin(vm.cSet, "member?", "include?")
	aliasBuiltin(vm.cSet, "===", "include?")
	aliasBuiltin(vm.cSet, "length", "size")
	defineBuiltinSecondName(vm.cSet, "inspect", "to_s")
}
