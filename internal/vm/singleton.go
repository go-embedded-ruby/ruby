package vm

import "github.com/go-embedded-ruby/ruby/internal/object"

// closeMetaclassChain wires the LAST link of the metaclass chain, which
// RClass.metaClass cannot reach on its own: the metaclass of a class with no
// superclass takes Class as its superclass —
//
//	RCLASS_SET_SUPER(metaclass, super ? ENSURE_EIGENCLASS(super) : rb_cClass)
//	                                     (make_metaclass, class.c v3_4_0:786)
//
// BasicObject is the only such class, so one link closes the whole chain:
// #<Class:A> -> #<Class:Object> -> #<Class:BasicObject> -> Class -> Module ->
// Object -> BasicObject. Every singleton class of a class then answers
// `.ancestors.include?(Class)`, inherits Class's instance methods, and responds
// to Class's class methods, none of which it could before.
//
// It runs once at boot, before any metaclass has been asked for, so the eager
// `mc.super = c.super.metaClass()` recursion inside metaClass finds the link
// already in place rather than building a chain that stops at nil.
func (vm *VM) closeMetaclassChain() {
	vm.cBasicObject.metaClass().super = vm.cClass
}

// registerSingleton installs the per-object singleton-method API:
// define_singleton_method and extend. Both work on ordinary objects (via a
// lazily-created singleton class) and on classes/modules (via their class
// methods). The `extended` hook fires when a module is mixed into an object.
func (vm *VM) registerSingleton() {
	vm.closeMetaclassChain()

	vm.cObject.define("define_singleton_method", func(vm *VM, self object.Value, args []object.Value, blk *Proc) object.Value {
		body := blk
		if body == nil {
			if len(args) > 1 {
				p, ok := args[1].(*Proc)
				if !ok {
					raise("TypeError", "wrong argument type %s (expected Proc)", classNameOf(args[1]))
				}
				body = p
			} else {
				raise("ArgumentError", "tried to create a method without a block")
			}
		}
		name := args[0].ToS()
		if t, ok := self.(*RClass); ok {
			vm.checkSingletonDefineFrozen(t)
			t.smethods[name] = &Method{name: name, proc: body, owner: t}
			bumpMethodSerial()
			vm.fireSingletonMethodHook(self, "singleton_method_added", name)
			return object.Symbol(name)
		}
		sc, ok := vm.ensureSingleton(self)
		if !ok {
			raise("TypeError", "can't define singleton method %q for %s", name, vm.classOf(self).name)
		}
		vm.checkSingletonDefineFrozen(self)
		sc.methods[name] = &Method{name: name, proc: body, owner: sc}
		bumpMethodSerial()
		vm.fireSingletonMethodHook(self, "singleton_method_added", name)
		return object.Symbol(name)
	})

	vm.cObject.define("extend", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) == 0 {
			raise("ArgumentError", "wrong number of arguments (given 0, expected 1+)")
		}
		// rb_obj_extend (eval.c) type-checks EVERY argument before extending,
		// and extending then modifies the receiver's singleton class, which a
		// frozen receiver refuses: Object.new.freeze.extend(Comparable) raises
		// FrozenError on ruby 4.0.5, where rbgo mixed the module in.
		for _, a := range args {
			if _, ok := a.(*RClass); !ok {
				raise("TypeError", "wrong argument type %s (expected Module)", classNameOf(a))
			}
		}
		// singleton_class_of (class.c) decides in this order: Integer, Float,
		// Symbol and Bignum have no singleton class at all (TypeError, never
		// FrozenError, although they are frozen); nil/true/false extend their
		// special singleton class NilClass/TrueClass/FalseClass, which is not
		// frozen; every other frozen receiver is refused.
		switch self.(type) {
		case object.Integer, object.Float, object.Symbol, *object.Bignum:
			raise("TypeError", "can't define singleton")
		case *object.String:
			// singleton_class_of's T_STRING arm: an interned (RSTRING_FSTR)
			// String is shared process-wide, so it is refused with TypeError
			// before the frozen check — `(-"zz").extend(M)` on ruby 4.0.5.
			if object.IsFString(self.(*object.String)) {
				raise("TypeError", "can't define singleton")
			}
		}
		if vm.specialSingletonClass(self) == nil && isFrozen(self) {
			vm.raiseFrozen(self)
		}
		for _, a := range args {
			mod := a.(*RClass)
			vm.extendObject(self, mod)
			// Hook: module.extended(object), if the module defines it.
			if hook := lookupSMethod(mod, "extended"); hook != nil {
				vm.invoke(hook, mod, []object.Value{self}, nil)
			}
		}
		return self
	})
}

// extendObject mixes mod into self's singleton class with no frozen check and
// no `extended` hook — MRI's rb_extend_object (eval.c), which Marshal.load's
// extmod path calls BEFORE r_leave freezes the object under freeze: true.
func (vm *VM) extendObject(self object.Value, mod *RClass) {
	if t, ok := self.(*RClass); ok {
		// C.extend(M): M (and every module M itself includes) becomes part of
		// C's singleton-class ancestry, so M's own instance methods *and* the
		// methods of its transitively-included modules all become class methods
		// of C. Mixing M into the metaclass's includes (rather than copying
		// M.methods) lets lookupSMethod walk the whole include tree — matching
		// MRI, where `extend M` inserts M's full ancestry into the singleton
		// class.
		mc := t.metaClass()
		mc.includes = append(mc.includes, mod)
	} else {
		// Any other object (incl. builtin-backed Array/String/… such as
		// $LOAD_PATH) mixes the module into its singleton class.
		// Object#extend refuses the immediates before reaching here; Marshal's
		// 'e' over an Integer/Symbol/Float does not, and singleton_class_of
		// raises this on ruby 4.0.5.
		sc, ok := vm.ensureSingleton(self)
		if !ok {
			raise("TypeError", "can't define singleton")
		}
		sc.includes = append(sc.includes, mod)
	}
	bumpMethodSerial()
}
