// Copyright (c) the go-embedded-ruby/ruby authors
//
// SPDX-License-Identifier: BSD-3-Clause

package vm

// registerTimeout creates the Timeout module and Timeout::Error < RuntimeError
// at boot, before the prelude runs, because Go-side libraries subclass
// Timeout::Error while they register (ConnectionPool::TimeoutError). The rest
// of the library -- Timeout.timeout, its watcher thread, ExitException -- is
// the Ruby of MRI's timeout gem, in prelude.rb.
func (vm *VM) registerTimeout() {
	mod := newClass("Timeout", nil)
	mod.isModule = true
	vm.consts["Timeout"] = mod
	mod.consts["Error"] = newClass("Timeout::Error", vm.consts["RuntimeError"].(*RClass))
}
