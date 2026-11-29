package vm

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-embedded-ruby/ruby/internal/object"
)

// ioFd returns o's descriptor for #fileno/#to_i/#inspect: the fixed 0/1/2 for
// the standard streams (registering them in the fd table), or a distinct
// synthetic descriptor assigned on first request for any other stream. rbgo has
// no OS fds, so this is an identity, not a real descriptor.
func (vm *VM) ioFd(o *IOObj) int {
	switch o.label {
	case "STDIN":
		vm.fdTable[0] = o
		return 0
	case "STDOUT":
		vm.fdTable[1] = o
		return 1
	case "STDERR":
		vm.fdTable[2] = o
		return 2
	}
	if o.fd == 0 {
		vm.nextFd++
		o.fd = vm.nextFd
		vm.fdTable[o.fd] = o
	}
	return o.fd
}

// ioPathString reports o's backing path (rb_io_path / rb_io_inspect's pathv): the
// explicit File/IO path, or a standard stream's "<NAME>" pseudo-path. The bool is
// false when no path is known (a plain fd wrapper or a pipe end), which #path
// renders as nil and #inspect as "fd N".
func ioPathString(o *IOObj) (string, bool) {
	if o.path != "" {
		return o.path, true
	}
	switch o.label {
	case "STDIN", "STDOUT", "STDERR":
		return "<" + o.label + ">", true
	}
	return "", false
}

// IOObj backs a Ruby IO and StringIO. A real IO (the $stdout/$stderr/$stdin
// streams) writes to / reads from an os-level writer/reader; a StringIO is an
// in-memory byte buffer with a read/write cursor. The two share the write path
// so puts/print/printf/<< work uniformly, and StringIO adds the read methods.
type IOObj struct {
	cls        *RClass // IO, StringIO or File — so classOf/is_a? are exact
	w          io.Writer
	buf        []byte // StringIO / File content (buffered in memory)
	pos        int    // read/write cursor
	isStr      bool   // buffer-backed (StringIO / File) vs writer-backed (real IO)
	sync       bool
	closed     bool
	label      string // "STDOUT"/"STDERR"/"STDIN" for inspect
	path       string // backing file path for a File stream (else "")
	writable   bool   // a File opened for writing — flush the buffer on flush/close
	lineno     int    // #lineno — advanced by each successful line read (gets/readline)
	rdClosed   bool   // #close_read (or a write-only mode) — reads raise "not opened for reading"
	wrClosed   bool   // #close_write (or a read-only mode) — writes raise "not opened for writing"
	appendMode bool   // opened in append mode ("a"/"a+") — every write lands at end-of-buffer
	// newline is the :newline option's write-side decorator ("crlf" or "cr", ""
	// for none): io.c turns it into an ECONV_*_NEWLINE_DECORATOR bit that the
	// write converter applies, translating every "\n" the stream is asked to
	// write. Only the stream path carries it — #syswrite and #write_nonblock go
	// to the descriptor and are not decorated.
	newline  string
	openMode string // the fopen-style access mode a file stream was opened with ("r", "w+", "ab"…)
	nonblock bool   // O_NONBLOCK is set (io/nonblock): false for a file, true for a pipe end
	// encSet records that #set_encoding has resolved this stream's encodings
	// against the defaults in force at that moment (io.c io_encoding_set →
	// rb_io_ext_int_to_enc). An empty extEnc then means "no encoding" — MRI's
	// fptr->encs.enc == NULL — rather than "fall back to Encoding.default_external",
	// so a later change to the defaults cannot move it.
	encSet      bool
	extEnc      string // external encoding name, "" ⇒ Encoding.default_external
	intEnc      string // internal encoding name, "" ⇒ none (nil)
	fd          int    // synthetic file descriptor for #fileno (0 ⇒ not yet assigned)
	binmode     bool   // opened in binary mode ("b"/binmode:) — #binmode? is true
	noAutoclose bool   // autoclose: false was requested — #autoclose? is false
	// close-on-exec defaults to set (#close_on_exec? is true), so the flag records
	// only its clearing — a zero-value IOObj reports close-on-exec, as MRI does.
	closeOnExecOff bool

	// lockFd is the real descriptor File#flock holds on path while a lock is
	// taken. A buffer-backed stream has no descriptor of its own (see ioFd), but
	// flock(2) is a property of an open file description and cannot be emulated,
	// so one is opened on demand and closed when the lock is released or the
	// stream is. hasLockFd distinguishes "not opened" from the valid fd 0.
	lockFd    int
	hasLockFd bool

	// strObj is the live String object backing a StringIO — MRI's StringIO holds
	// (and mutates in place) the very String passed to it, so #string returns that
	// same object (identity) and writes/truncation are visible through it. buf is
	// kept in sync with strObj on every mutation. strNil marks a StringIO whose
	// backing string has been dropped (set to nil), as StringIO.open does after
	// yielding: #string then returns nil.
	strObj    *object.String
	strNil    bool
	rdModeOff bool // StringIO opened without a read half (write-only mode) — #close_read raises
	wrModeOff bool // StringIO opened without a write half (read-only mode) — #close_write raises

	// Pipe ends (IO.pipe) share a single byte buffer in *pipe. The write end
	// appends; the read end drains from pipe.rpos. Because subprocess execution
	// in this VM is synchronous (Process.spawn / Kernel.exec run to completion
	// before returning), the buffer is fully populated by the time a reader
	// drains it, so a buffered model faithfully reproduces the blocking-read and
	// EOF behaviour Puppet's execute loop relies on. reopened tracks the IO a
	// standard stream (STDOUT/STDERR) was rebound to via #reopen, so a forked
	// block's writes (and Kernel.exec's captured output) land on the pipe.
	pipe       *pipeBuf
	pipeSynced int // bytes of pipe.data already folded into this reader's buf
	isWriteEnd bool
	reopened   *IOObj

	// duplex marks MRI's FMODE_DUPLEX: a stream with independent read and write
	// halves, which only IO.popen in a "+" mode creates. It is what #close_read /
	// #close_write mean by "duplexed" — a File opened "r+" is readable AND writable
	// but NOT duplex, and shutting one of its halves is an error.
	duplex bool

	// popen marks a stream IO.popen created and records the child it ran. That
	// child has already finished — the process model above is synchronous — so buf
	// holds its whole output; bytes written to the stream are kept in popen.stdin,
	// out of the buffer being read, and cannot reach a child that is already gone.
	popen *popenProc

	// dirty holds the file ranges written but not yet flushed (io_dirty.go):
	// a flush writes these, never the whole buffer. It is MRI's fptr->wbuf, and
	// the ONLY record that something is pending (pending()): a separate flag
	// beside it could say "pending" with no range to write, and did (#974).
	dirty []ioSpan

	// ungetLo/ungetHi bound the bytes #ungetc/#ungetbyte spliced into buf on a
	// file stream, which are not the file's (io_pushback.go). Empty when equal.
	ungetLo, ungetHi int
	// fdAt is where MRI's descriptor is while its read buffer holds no file
	// bytes; a failed io_unread leaves the cursor there (io_pushback.go).
	fdAt int
	// ident is the regular file this stream opened, which a write back by
	// path must still find there (io_identity.go). Nil when there is none.
	ident os.FileInfo
	// pin is a descriptor held on that file, only to keep its inode number
	// from being reused while the stream is open (io_identity.go). Nil where
	// the platform needs none or the file refused it.
	pin *os.File
}

// pipeBuf is the shared byte channel behind an IO.pipe reader/writer pair. Each
// end records its own closing: wClosed is EOF for the reader, and rClosed is the
// broken pipe a further write reports (Errno::EPIPE).
type pipeBuf struct {
	data    []byte
	rpos    int
	wClosed bool
	rClosed bool
}

// pipeEndClosed records the closing of one end of a pipe on the shared buffer, so
// the other end sees what closing it means: a closed write end is end-of-file for
// the reader, and a closed read end makes a further write a broken pipe.
func (o *IOObj) pipeEndClosed() {
	if o.pipe == nil {
		return
	}
	if o.isWriteEnd {
		o.pipe.wClosed = true
		return
	}
	o.pipe.rClosed = true
}

func (o *IOObj) ToS() string {
	if o.isStr {
		return "#<StringIO>"
	}
	return "#<IO:<" + o.label + ">>"
}
func (o *IOObj) Inspect() string { return o.ToS() }
func (o *IOObj) Truthy() bool    { return true }

// writeBytes appends p to the stream (advancing the StringIO cursor, overwriting
// then extending) and returns the byte count.
func (o *IOObj) writeBytes(p []byte) int {
	// A standard stream reopened onto another IO (Puppet's safe_posix_fork does
	// STDOUT.reopen(pipe_writer)) forwards its writes to that target. Follow the
	// chain iteratively with a cycle guard so a degenerate self/loop reopen
	// (e.g. STDOUT.reopen($stdout)) cannot recurse without bound.
	for cur, seen := o, map[*IOObj]bool{}; cur.reopened != nil && cur.reopened != cur && !seen[cur]; {
		seen[cur] = true
		cur = cur.reopened
		o = cur
	}
	if o.pipe != nil && o.isWriteEnd {
		// Writing a pipe whose read end has gone is a broken pipe. MRI 4.0.5
		// reports Errno::EPIPE "Broken pipe" and does not die from SIGPIPE, which
		// is what core/io/shared/write.rb asserts for #write, #syswrite and
		// #write_nonblock alike.
		if o.pipe.rClosed {
			raise("Errno::EPIPE", "Broken pipe")
		}
		o.pipe.data = append(o.pipe.data, p...)
		return len(p)
	}
	// A stream from IO.popen buffers the child's whole output; a write must not
	// land in it. See popenProc: the child has already finished, so the bytes are
	// kept and counted but go nowhere.
	if o.popen != nil {
		o.popen.stdin = append(o.popen.stdin, p...)
		return len(p)
	}
	if o.isStr {
		o.unreadPushback(true) // rb_io_check_writable → io_unread (#974)
		if o.appendMode {      // append mode: every write lands at end, ignoring position
			o.pos = len(o.buf)
		}
		if end := o.pos + len(p); end > len(o.buf) {
			o.buf = append(o.buf, make([]byte, end-len(o.buf))...)
		}
		copy(o.buf[o.pos:], p)
		if o.path != "" { // bytes accepted but not on disk: MRI's fptr->wbuf
			o.markDirty(o.pos, o.pos+len(p))
		}
		o.pos += len(p)
		o.fdAt = o.pos // a write leaves rbuf empty and the descriptor past it
		o.syncStr()
		if o.sync { // sync=true: a File's writes reach disk immediately (no buffering)
			ioFlush(o)
		}
		return len(p)
	}
	n, _ := o.w.Write(p)
	return n
}

func (o *IOObj) writeStr(s string) int { return o.writeBytes(o.newlineConv([]byte(s))) }

// newlineConv is the write half of io.c's newline decorators
// (ECONV_CRLF_NEWLINE_DECORATOR / ECONV_CR_NEWLINE_DECORATOR), which the
// :newline option asks for: every "\n" written to the stream becomes "\r\n" or
// "\r". :lf and :universal have no write-side effect — universal is a READ
// decorator — so they leave the bytes alone, as MRI does.
func (o *IOObj) newlineConv(p []byte) []byte {
	var nl string
	switch o.newline {
	case "crlf":
		nl = "\r\n"
	case "cr":
		nl = "\r"
	default:
		return p
	}
	return bytes.ReplaceAll(p, []byte("\n"), []byte(nl))
}

// syncStr mirrors the working buffer back into the backing String object of a
// StringIO so that #string (which returns that very object) and any external
// reference to it observe writes and truncation. It is a no-op for a real IO or
// a File (no backing String object).
func (o *IOObj) syncStr() {
	if o.strObj != nil {
		o.strObj.SetBytes(o.buf)
	}
}

// pipeRefresh folds any newly written pipe bytes into the reader's own buf/pos
// view so the existing StringIO read methods (read/gets/eof?) operate on the
// latest pipe contents. Bytes are appended rather than the whole buffer being
// re-snapshotted, so characters pushed back with #ungetc/#ungetbyte (which are
// spliced into buf ahead of the cursor) survive a refresh. It is a no-op for
// non-pipe streams.
func (o *IOObj) pipeRefresh() {
	if o.pipe != nil && !o.isWriteEnd && o.pipeSynced < len(o.pipe.data) {
		o.buf = append(o.buf, o.pipe.data[o.pipeSynced:]...)
		o.pipeSynced = len(o.pipe.data)
	}
}

// pipeWriterClosed reports whether the write end of a pipe reader has been
// closed (EOF) — used by read_nonblock and IO.select to model EOF.
func (o *IOObj) pipeWriterClosed() bool {
	return o.pipe != nil && o.pipe.wClosed
}

// registerIO installs the IO class with the writing methods, the StringIO class
// (read + write), and the standard streams as both globals ($stdout/$stderr/
// $stdin) and constants (STDOUT/STDERR/STDIN). Kernel#puts/print/p are routed
// through the current $stdout so reassigning it (e.g. to a StringIO) captures
// output, as in MRI.
func (vm *VM) registerIO() {
	cIO := newClass("IO", vm.cObject)
	vm.consts["IO"] = cIO
	// The IO#seek whence constants live on IO (File inherits them, File < IO). IO
	// also mixes in File::Constants so IO::RDONLY and friends resolve, as in MRI.
	for name, val := range map[string]int64{
		"SEEK_SET": 0, "SEEK_CUR": 1, "SEEK_END": 2, "SEEK_DATA": 3, "SEEK_HOLE": 4,
	} {
		cIO.consts[name] = object.IntValue(val)
	}
	// `require "fcntl"` installs the Fcntl constant module (ext/fcntl/fcntl.c),
	// and `require "io/nonblock"` the IO#nonblock accessors
	// (ext/io/nonblock/nonblock.c) — both lazily as MRI does, so neither resolves
	// before its require. The featureHooks map is already created by registerPrime,
	// which runs first.
	vm.featureHooks["fcntl"] = vm.installFcntl
	// ⛔ The sockets are installed from the SAME hook, not from their own
	// registration: one place decides what `require "io/nonblock"` adds, so the
	// two cannot drift apart. The socket classes exist from startup, so they are
	// already there when this fires.
	vm.featureHooks["io/nonblock"] = func() {
		installIONonblock(cIO)
		vm.installSocketNonblock()
	}
	// IO::WaitReadable / IO::WaitWritable (io.c Init_IO) are the marker modules a
	// non-blocking read or write raises with: IO::EAGAINWaitReadable is an
	// Errno::EAGAIN subclass that includes IO::WaitReadable, so `rescue
	// IO::WaitReadable` and `e.is_a?(Errno::EAGAIN)` both hold — MRI 4.0.5 on this
	// host reports IO::EAGAINWaitReadable "Resource temporarily unavailable - read
	// would block" and [true, true] for those two predicates. EWOULDBLOCK is EAGAIN
	// on every platform rbgo targets, so IO::EWOULDBLOCKWait* is the very same
	// class under a second name, as MRI makes it.
	eagain := vm.consts["Errno::EAGAIN"].(*RClass) // registered with File, above
	for _, w := range []string{"WaitReadable", "WaitWritable"} {
		mod := newClass("IO::"+w, nil)
		mod.isModule = true
		cIO.consts[w], vm.consts["IO::"+w] = mod, mod
		exc := newClass("IO::EAGAIN"+w, eagain)
		exc.includes = append(exc.includes, mod)
		for _, name := range []string{"EAGAIN" + w, "EWOULDBLOCK" + w} {
			cIO.consts[name], vm.consts["IO::"+name] = exc, exc
		}
	}
	if fc, ok := vm.consts["File"].(*RClass).consts["Constants"].(*RClass); ok {
		cIO.includes = append(cIO.includes, fc)
	}
	// IO.try_convert(obj): obj if it is an IO, else its #to_io conversion, else nil.
	cIO.smethods["try_convert"] = &Method{name: "try_convert", owner: cIO,
		native: func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
			return vm.tryConvert(args[0], cIO, "to_io")
		}}
	defIOWrite(cIO)
	defStringIORead(cIO) // IO carries the read protocol too ($stdin, File streams)
	defIOReadExtra(cIO)
	defIOSeekable(cIO) // pread/pwrite/sysseek/binmode?/autoclose — IO+File, not StringIO

	// fileno / to_i: the stream's descriptor. The standard streams are 0/1/2; any
	// other IO gets a distinct synthetic descriptor on first request. rbgo has no
	// real file descriptors, so this is an identity, not an OS fd. StringIO has no
	// #fileno, so it is defined only here on IO. A closed stream raises IOError.
	vm.nextFd = 2 // synthetic descriptors for non-standard streams start at 3
	vm.fdTable = map[int]*IOObj{}
	fileno := func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		return object.IntValue(int64(vm.ioFd(o)))
	}
	cIO.define("fileno", fileno)
	aliasBuiltin(cIO, "to_i", "fileno") // a genuine alias: #original_name is :fileno, measured

	// IO#pid (rb_io_pid): the pid of the child a stream was opened onto — only
	// IO.popen makes one — and nil for every other stream. A closed stream raises
	// IOError, as GetOpenFile does.
	cIO.define("pid", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		if o.popen == nil {
			return object.NilV
		}
		return object.IntValue(o.popen.pid)
	})
	// IO#to_io returns the IO itself (rb_io_to_io), for open or closed streams.
	cIO.define("to_io", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return self
	})
	// IO#path (rb_io_path) returns the stream's backing path: the path given at
	// creation (File.open, or IO.new's path: option), the "<STDIN>"/"<STDOUT>"/
	// "<STDERR>" pseudo-path of a standard stream, or nil when none is known (a
	// plain fd wrapper or a pipe end). IO#to_path is a true alias.
	cIO.define("path", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		if p, ok := ioPathString(self.(*IOObj)); ok {
			return object.NewString(p)
		}
		return object.NilV
	})
	defineBuiltinSecondName(cIO, "to_path", "path")
	// IO#inspect (rb_io_inspect): "#<Class:PATH>" when a path is known — a closed
	// path stream appends " (closed)" — else "#<Class:fd N>" for an open plain
	// descriptor and "#<Class:(closed)>" once it is closed. Defining it on IO (not
	// inheriting Object#inspect) makes IO its Method object's owner, as in MRI.
	cIO.define("inspect", func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		var b strings.Builder
		b.WriteString("#<")
		b.WriteString(vm.classOf(self).name)
		b.WriteByte(':')
		if p, ok := ioPathString(o); ok {
			b.WriteString(p)
			if o.closed {
				b.WriteString(" (closed)")
			}
		} else if o.closed {
			b.WriteString("(closed)")
		} else {
			b.WriteString("fd ")
			b.WriteString(strconv.Itoa(vm.ioFd(o)))
		}
		b.WriteByte('>')
		return object.NewString(b.String())
	})
	// IO#close_on_exec? / #close_on_exec= (rb_io_close_on_exec_p / _set): the flag
	// defaults to set; assigning a false/nil value clears it, any other value sets
	// it. Both raise IOError on a closed stream.
	cIO.define("close_on_exec?", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		return object.Bool(!o.closeOnExecOff)
	})
	cIO.define("close_on_exec=", func(_ *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		o.closeOnExecOff = !args[0].Truthy()
		return args[0]
	})
	// IO#dup (rb_io_dup) returns an independent IO on a duplicated descriptor: a
	// fresh synthetic fd, its own open/close state, and — as MRI documents — the
	// autoclose and close-on-exec flags always set on the new object regardless of
	// the receiver's. A closed receiver raises IOError.
	cIO.define("dup", func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		cp := *o
		cp.fd = 0                 // a distinct descriptor is assigned on first #fileno
		cp.noAutoclose = false    // dup always sets autoclose on the new IO
		cp.closeOnExecOff = false // dup always sets close-on-exec on the new IO
		vm.ioFd(&cp)              // assign it now so #fileno already differs from the receiver's
		return &cp
	})
	// IO#initialize (rb_io_initialize) reassociates the receiver with an existing
	// descriptor: the fd is coerced with #to_int (an IO/nil/String is a TypeError),
	// looked up (an unknown one raises Errno::EBADF, a closed one IOError), and the
	// receiver adopts its buffer, path and access mode.
	cIO.define("initialize", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		pos, opts := splitIOOpts(args)
		if len(pos) < 1 || len(pos) > 2 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 1..2)", len(pos))
		}
		var fd int
		switch fv := pos[0].(type) {
		case object.Integer:
			fd = clampInt(fv)
		default:
			if vm.respondsToDynamic(pos[0], "to_int") {
				fd = clampInt(vm.repeatLong(pos[0]))
			} else {
				raise("TypeError", "no implicit conversion of %s into Integer", classNameOf(pos[0]))
			}
		}
		src, ok := vm.fdTable[fd]
		if !ok {
			raise("Errno::EBADF", "Bad file descriptor - fd %d", fd)
		}
		if src.closed {
			raise("IOError", "closed stream")
		}
		o.fd, o.closed = fd, false
		vm.ioAdoptDescriptor(o, src, pos, opts)
		vm.fdTable[fd] = o // #fileno now returns this descriptor for the receiver
		return self
	})
	vm.setInstanceVisibility(cIO, "initialize", visPrivate) // MRI keeps #initialize private

	cStringIO := newClass("StringIO", vm.cObject)
	vm.consts["StringIO"] = cStringIO
	defIOWrite(cStringIO)
	defStringIORead(cStringIO)
	defIOReadExtra(cStringIO)
	defStringIOExtra(vm, cStringIO)

	// The standard streams carry their real access half: $stdout/$stderr are
	// write-only (a read raises "not opened for reading") and $stdin read-only (a
	// write raises "not opened for writing"), as MRI's fd modes dictate.
	stdout := &IOObj{cls: cIO, w: vm.out, label: "STDOUT", rdClosed: true}
	// STDERR is synchronous by default (MRI: STDERR.sync == true), unlike STDOUT.
	stderr := &IOObj{cls: cIO, w: vm.errOut, label: "STDERR", sync: true, rdClosed: true}
	stdin := &IOObj{cls: cIO, isStr: true, label: "STDIN", wrClosed: true} // empty input by default
	vm.consts["STDOUT"], vm.consts["STDERR"], vm.consts["STDIN"] = stdout, stderr, stdin
	vm.globals["$stdout"], vm.globals["$stderr"], vm.globals["$stdin"] = stdout, stderr, stdin

	// Kernel#warn builds one message — each argument on its own line, a newline
	// appended only when it does not already end with one — and routes it through
	// Warning.warn(message, category:) so a program that overrides Warning.warn (or
	// reads the category) sees it, as in MRI. A String category is converted to a
	// Symbol (anything else is a TypeError); a category whose warnings are disabled
	// (Warning[category] is false) is dropped, and an unknown category raises. The
	// uplevel: keyword names a caller frame whose "path:lineno: " is prepended to
	// the message (see warnUplevelPrefix). With no message it does nothing.
	vm.cObject.define("warn", func(vm *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		var category object.Value = object.NilV
		pos := args
		var uplevel object.Value = object.NilV
		if kw := trailingKwHash(args); kw != nil {
			pos = args[:len(args)-1]
			if v, ok := kw.Get(object.SymVal("category")); ok {
				category = v
			}
			if v, ok := kw.Get(object.SymVal("uplevel")); ok {
				uplevel = v
			}
		}
		// error.c v3_4_0 rb_warn_m wraps its WHOLE body in
		// `if (!NIL_P(ruby_verbose) && argc > 0)`, so a $VERBOSE of nil (the -W0
		// level) makes Kernel#warn a no-op — nothing is written, nothing is
		// validated and Warning.warn is not called. $VERBOSE false still warns.
		if !vm.warnEnabled() || len(pos) == 0 {
			return object.NilV
		}
		lev := int64(0)
		if !object.IsNil(uplevel) {
			// rb_warn_m runs the level through NUM2LONG, so a Float or a Rational
			// truncates and anything with no integer conversion is a TypeError. The
			// conversion runs ONCE: a to_int that counts its calls must not see two.
			lev = int64(vm.toIntCoerce(uplevel))
			if lev < 0 {
				raise("ArgumentError", "negative level (%d)", lev)
			}
		}
		// rb_warn_m keeps a lone message that already ends in a newline VERBATIM
		// (`if (argc > 1 || !NIL_P(uplevel) || !end_with_asciichar(str, '\n'))`
		// guards the rewrite); everything else is assembled by rb_io_puts, which is
		// why `warn(["a", "b"])` writes two lines rather than an inspected Array,
		// and why an empty Array writes nothing at all.
		var b strings.Builder
		first, lone := pos[0].(*object.String)
		if lone && len(pos) == 1 && object.IsNil(uplevel) && strings.HasSuffix(first.Str(), "\n") {
			b.WriteString(first.Str())
		} else {
			if !object.IsNil(uplevel) {
				b.WriteString(vm.warnUplevelPrefix(lev))
			}
			// Kernel#warn assembles ONE message through rb_io_puts's line shaping and
			// then hands it to Warning.warn, so the pieces rb_io_writev would have
			// written separately are simply appended to the same buffer here.
			write := func(ss ...string) {
				for _, s := range ss {
					b.WriteString(s)
				}
			}
			for _, a := range pos {
				vm.ioPutsValueRec(write, a, nil)
			}
		}
		if b.Len() == 0 {
			return object.NilV
		}
		if !object.IsNil(category) {
			// rb_warn_m runs the category through rb_to_symbol_type, which is
			// rb_convert_type_with_id(val, T_SYMBOL, "Symbol", idTo_sym): anything
			// that answers #to_sym converts, and only a value that does not (or
			// whose #to_sym returns a non-Symbol) is the TypeError. A String
			// converts through its own String#to_sym, so it needs no case of its
			// own here.
			if _, isSym := category.(object.Symbol); !isSym {
				cls := vm.classOf(category).name
				if !vm.respondsToConversion(category, "to_sym") {
					raise("TypeError", "no implicit conversion of %s into Symbol", cls)
				}
				conv := vm.send(category, "to_sym", nil, nil)
				sym, isSym := conv.(object.Symbol)
				if !isSym {
					raise("TypeError", "can't convert %s to Symbol (%s#to_sym gives %s)",
						cls, cls, vm.classOf(conv).name)
				}
				category = sym
			}
			// Warning[category] filters the message (and raises for an unknown one).
			if !vm.send(vm.consts["Warning"], "[]", []object.Value{category}, nil).Truthy() {
				return object.NilV
			}
		}
		// Dispatch through warningWarn, the one place that performs a Warning.warn
		// call (and applies error.c rb_warn_category's arity rule) — the same door
		// every internal rb_warn now uses via writeWarningStr.
		return vm.warningWarn(object.NewString(b.String()), category)
	})

	// File streams: File.open returns a buffered, file-backed IO carrying the
	// same read+write protocol (File acts as an IO subtype). The block form
	// flushes and closes afterwards, returning the block's value.
	cFile := vm.consts["File"].(*RClass)
	cFile.super = cIO // File < IO, inheriting the read+write protocol; is_a?(IO) holds
	cFile.smethods["open"] = &Method{name: "open", owner: cFile, native: func(vm *VM, self object.Value, args []object.Value, blk *Proc) object.Value {
		o := vm.openFileArgs(fileRecvClass(self, cFile), args) // openFileArgs rejects a missing path
		if blk == nil {
			return o
		}
		// rb_io_s_open closes through the Ruby-level #close, so a subclass that
		// overrides it runs and an exception it raises propagates — except the
		// IOError "closed stream" of a block that closed the file itself. When the
		// block raises too, the block's exception is the one that escapes.
		return vm.ioYieldAndClose(o, blk)
	}}
	// File.new opens a file-backed IO like File.open, but never takes a block (it
	// always returns the open stream). A missing path argument is an ArgumentError.
	cFile.smethods["new"] = &Method{name: "new", owner: cFile, native: func(vm *VM, self object.Value, args []object.Value, blk *Proc) object.Value {
		if len(args) == 0 {
			raise("ArgumentError", "wrong number of arguments (given 0, expected 1..3)")
		}
		// rb_io_s_new warns when handed a block it will not call: File.new always
		// returns the open stream, and only File.open yields it.
		if blk != nil {
			vm.rbWarn("File::new() does not take block; use File::open() instead")
		}
		return vm.openFileArgs(fileRecvClass(self, cFile), args)
	}}

	// fileRecvClass is declared below; File.open and File.new both build an
	// instance of the class they were CALLED on, so a File subclass yields its own
	// instances (and its own #close override runs at the end of the block).
	// File instance metadata operations. Puppet's replace_file writes to a
	// Uniquefile (a DelegateClass(File)) and then chmod/chowns it before renaming
	// it into place, so the open File needs path/chmod/chown that act on its
	// backing path. They flush the buffer first so the on-disk file reflects the
	// writes the caller has made.
	cFile.define("path", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.NewString(self.(*IOObj).path)
	})
	cFile.define("to_path", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.NewString(self.(*IOObj).path)
	})
	cFile.define("chmod", func(_ *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioFlush(o)
		if err := fileChmod(o.path, chmodMode(int64(intArg(args[0])))); err != nil {
			raise("Errno::ENOENT", "No such file or directory @ apply2files - %s", o.path)
		}
		return object.IntValue(0)
	})
	cFile.define("chown", func(_ *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioFlush(o)
		if err := fileChown(o.path, chownID(args[0]), chownID(args[1])); err != nil {
			raise("Errno::ENOENT", "No such file or directory @ apply2files - %s", o.path)
		}
		return object.IntValue(0)
	})
	// File#size is rb_file_size: an fstat on the OPEN descriptor, so it reports
	// what the file is now — including a change another stream made since this one
	// was opened — and keeps reporting the size the descriptor still holds after
	// the path has been unlinked. The buffer is flushed first so this stream's own
	// unwritten bytes are counted, and the buffer's length is the answer once the
	// path is gone, which is the descriptor MRI still has.
	cFile.define("size", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		ioFlush(o)
		if o.writable {
			// rb_file_size: flush_before_seek on a writable stream, whose
			// io_unread drops what #ungetc pushed back (#974). A read-only
			// stream keeps it, and its buffer answers without it below.
			o.unreadPushback(true)
		}
		// fstat(2) of the file the stream opened: the path's answer only while
		// it still names that file (io_identity.go), the buffer's otherwise.
		if st, err := os.Stat(o.path); err == nil && o.namesOpenedFile(st) {
			return object.IntValue(st.Size())
		}
		return object.IntValue(int64(len(o.diskBytes())))
	})
	cFile.define("flock", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		return vm.fileFlock(self.(*IOObj), clampInt(vm.toIntCoerce(args[0])))
	})
	// IO.read/binread/write/binwrite/foreach/readlines, installed identically on IO
	// and File (File.readlines/foreach included) now that both classes exist.
	vm.registerIOClassMethods(cIO, cFile)

	// Kernel#open opens a path the way File.open does (block form yields the stream
	// and closes it afterwards). The "|command" subprocess form is not supported in
	// this synchronous VM, so it surfaces as Errno::ENOENT — a caller that rescues a
	// failed open then treats the argument as a real path, as MRI code commonly does.
	vm.cObject.define("open", func(vm *VM, _ object.Value, args []object.Value, blk *Proc) object.Value {
		if len(args) == 0 {
			raise("ArgumentError", "wrong number of arguments (given 0, expected 1+)")
		}
		// io.c v3_4_0 rb_f_open tests `rb_respond_to(argv[0], to_open)` FIRST, before
		// it ever looks at the argument as a path: an object that answers #to_open is
		// REDIRECTED — open calls it with the remaining arguments (keywords included,
		// RB_PASS_CALLED_KEYWORDS) and hands back whatever it returns, whatever that
		// is. With a block, `rb_ensure(rb_yield, io, io_close, io)` yields the result
		// and closes it afterwards, and io_close is a CHECKED call, so a value that
		// does not answer #close (the specs return a Symbol) is left alone.
		if vm.respondsToDynamic(args[0], "to_open") {
			io := vm.send(args[0], "to_open", args[1:], nil)
			if blk == nil {
				return io
			}
			defer func() {
				if vm.respondsToDynamic(io, "close") {
					vm.send(io, "close", nil, nil)
				}
			}()
			return vm.callBlock(blk, []object.Value{io})
		}
		if name := pathArg(vm, args[0]); strings.HasPrefix(name, "|") {
			raise("Errno::ENOENT", "No such file or directory @ rb_sysopen - %s", name)
		}
		return vm.send(cFile, "open", args, blk)
	})
}

// warnUplevelPrefix is the "path:lineno: warning: " that Kernel#warn prepends
// when a uplevel: level is given — error.c v3_4_0 rb_warn_m, which takes the
// location from rb_ec_backtrace_location_ary(ec, lev + 1, 1, TRUE) and formats
// it as rb_sprintf("%s:%ld: warning: ", path, lineno); when that call yields no
// location (a level past the bottom of the stack) the prefix is the bare
// "warning: ".
//
// The `+ 1` in MRI skips the frame of the `warn` cfunc itself, so level 0 names
// the frame that CALLED warn. rbgo pushes no frame for a native method, so that
// frame is already the top of frameNames and the level indexes straight down
// from it: level 0 is len(frameNames)-1, level n is n frames further out. A
// level that walks off the bottom reports no location, which is what makes
// `warn "x", uplevel: 100` print "warning: x" rather than a fabricated frame.
//
// This used to be unconditionally "warning: ", because the parser's AST carried
// no source positions and no frame could supply a line. PR #645 built MRI's
// compressed insns_info/positions table on go-ruby-parser v0.3.0's
// ast.Program.Lines, so frameLine is now calc_lineno over the frame's
// (iseq, pc) pair and there IS a caller line to prepend.
func (vm *VM) warnUplevelPrefix(lev int64) string {
	// len(frameNames) is an int, so a level that cannot even be held in one is
	// past the bottom of any stack — checked before the conversion narrows it.
	if lev > int64(len(vm.frameNames)) {
		return "warning: "
	}
	i := len(vm.frameNames) - 1 - clampInt(lev)
	if i < 0 {
		return "warning: "
	}
	// MRI formats the location unconditionally once it HAS one, so a frame whose
	// line is unknown reports ":0:" rather than dropping to the bare prefix — the
	// path is still the truth about where the caller is.
	return vm.frameFileLabel(i) + ":" + strconv.Itoa(vm.frameLine(i)) + ": warning: "
}

// File open-mode flag constants (File::RDWR etc.). The values are the canonical
// POSIX ones, fixed here so behaviour is identical on every OS the test gate runs
// on rather than reflecting the host's <fcntl.h>.
const (
	fO_RDONLY = 0x0
	fO_WRONLY = 0x1
	fO_RDWR   = 0x2
	fO_APPEND = 0x8
	fO_CREAT  = 0x40
	fO_EXCL   = 0x80
	fO_TRUNC  = 0x200
)

// fileFlagConsts maps File::Constants open-mode names to their numeric flag
// value (a bitwise OR of these is what File.open's integer-mode form accepts).
var fileFlagConsts = map[string]int64{
	"RDONLY": fO_RDONLY, "WRONLY": fO_WRONLY, "RDWR": fO_RDWR,
	"APPEND": fO_APPEND, "CREAT": fO_CREAT, "EXCL": fO_EXCL, "TRUNC": fO_TRUNC,
}

// fileExtraConsts holds the remaining File::Constants that are not open-mode
// flags: the flock() operations (LOCK_*) and the open flags rbgo does not act on
// but which must still be defined (fixed to their canonical Linux values here, as
// the specs only assert the constants exist).
var fileExtraConsts = map[string]int64{
	"LOCK_SH": 0x1, "LOCK_EX": 0x2, "LOCK_NB": 0x4, "LOCK_UN": 0x8,
	"NONBLOCK": 0x800, "NOCTTY": 0x100, "SYNC": 0x101000, "SHARE_DELETE": 0x0,
}

// flagsToMode maps an integer open-mode (a bitwise OR of File::RDWR/CREAT/...) to
// the access-mode string openFileIO understands. RDWR/WRONLY without APPEND or
// O_RDONLY-only reads map to the closest fopen-style mode; APPEND maps to "a".
func flagsToMode(flags int64) string {
	switch {
	case flags&fO_APPEND != 0:
		if flags&fO_RDWR != 0 {
			return "a+"
		}
		return "a"
	case flags&fO_RDWR != 0:
		// RDWR with CREAT (the Uniquefile temp-file path) starts from an empty,
		// freshly created file, like "w+"; plain RDWR keeps existing content, "r+".
		if flags&fO_CREAT != 0 {
			return "w+"
		}
		return "r+"
	case flags&fO_WRONLY != 0:
		return "w"
	default:
		return "r"
	}
}

// stringIOModeVal resolves a StringIO mode argument to either an Integer flag set
// or a String access mode: Integer and String are taken directly, and any other
// object is converted via #to_str (raising TypeError otherwise). Keeping the
// Integer form (rather than mapping it to an fopen-style string) preserves the
// O_TRUNC / access bits that a lossy string mapping would drop.
func stringIOModeVal(vm *VM, v object.Value) object.Value {
	switch v.(type) {
	case object.Integer, *object.String:
		return v
	}
	if vm.respondsToDynamic(v, "to_str") {
		if s, ok := vm.send(v, "to_str", nil, nil).(*object.String); ok {
			return s
		}
	}
	raise("TypeError", "no implicit conversion of %s into String", classNameOf(v))
	return nil
}

// stringIOFlagBits decodes an Integer StringIO mode (a bit-OR of IO/File open
// flags) into its capabilities. The access bits (RDONLY/WRONLY/RDWR) set read /
// write; O_TRUNC empties the buffer; O_APPEND forces writes to the end. Unlike a
// mapping through an fopen-style string, a bare WRONLY does not imply truncation.
func stringIOFlagBits(flags int64) (read, write, trunc, appnd bool) {
	switch flags & 0x3 { // O_RDONLY / O_WRONLY / O_RDWR
	case fO_WRONLY:
		read, write = false, true
	case fO_RDWR:
		read, write = true, true
	default: // fO_RDONLY
		read, write = true, false
	}
	return read, write, flags&fO_TRUNC != 0, flags&fO_APPEND != 0
}

// stringIOModeFlags decodes a StringIO access mode ("r", "r+", "w", "w+", "a",
// "a+") into its capabilities: whether reads and writes are permitted, whether
// the buffer is truncated on open ("w"/"w+"), and whether writes append ("a"/"a+").
// The mode may carry trailing flags (":BINARY", "b", "t"), which do not affect
// these bits. An unrecognised mode raises ArgumentError, as MRI does.
func stringIOModeFlags(mode string) (read, write, trunc, appnd bool) {
	base := mode
	if i := strings.IndexByte(base, ':'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, "bt")
	plus := strings.Contains(base, "+")
	switch {
	case strings.HasPrefix(base, "r"):
		return true, plus, false, false
	case strings.HasPrefix(base, "w"):
		return plus, true, true, false
	case strings.HasPrefix(base, "a"):
		return plus, true, false, true
	}
	raise("ArgumentError", "invalid access mode %s", mode)
	return false, false, false, false
}

// openFileArgs opens a file for File.open / File.new / Kernel#open, following
// io.c rb_scan_args "12:": the arguments are (path, [mode], [perm], **opts) with
// a trailing Hash taken as options rather than the mode. The access mode comes
// from the positional mode (a String or an Integer flag set) or the :mode
// option; the external/internal encoding comes from the mode string's
// ":ext[:int]" suffix or the :encoding / :external_encoding / :internal_encoding
// options (rb_io_extract_modeenc), and is recorded on the stream so reads honour
// it. A trailing Hash mode argument is thus no longer mistaken for a mode String.
func (vm *VM) openFileArgs(cls *RClass, args []object.Value) *IOObj {
	pos, opts := splitIOOpts(args)
	// rb_scan_args "12:" — path, an optional mode and an optional permission,
	// and nothing else. A fourth positional argument is not an options Hash, so
	// MRI counts it and refuses.
	if len(pos) == 0 || len(pos) > 3 {
		raise("ArgumentError", "wrong number of arguments (given %d, expected 1..3)", len(pos))
	}
	// rb_file_initialize (io.c): with fewer than three positional arguments, a
	// first argument that converts through #to_int is a DESCRIPTOR rather than a
	// path, and the call is IO#initialize on it. The permission argument is what
	// rules that out — it is meaningless for an already-open descriptor, which is
	// why File.new(fd, mode, perm) is a TypeError about the path instead.
	if len(pos) < 3 {
		if fd, ok := vm.ioFdArg(pos[0]); ok {
			return vm.ioAdoptFd(cls, fd, pos, opts)
		}
	}
	path := pathArg(vm, pos[0])
	ms := vm.ioResolveModeEnc(pos, opts)
	// rb_io_extract_modeenc's *vperm_p: the third positional argument, which the
	// :perm option may supply instead but never as well.
	perm, permGiven := int64(0o666), false
	if len(pos) > 2 && !object.IsNil(pos[2]) {
		perm, permGiven = vm.repeatLong(pos[2]), true
	}
	if opts != nil {
		if v, ok := opts.Get(object.Symbol("perm")); ok && !object.IsNil(v) {
			if permGiven {
				raise("ArgumentError", "perm specified twice")
			}
			perm, permGiven = vm.repeatLong(v), true
		}
	}
	o := openFileSpec(cls, path, &ms, perm, permGiven)
	o.extEnc, o.intEnc, o.binmode, o.newline = ms.extEnc, ms.intEnc, ms.binmode, ms.newline
	vm.trackOpenFile(o) // door 1 of 5: File.new / File.open / IO.new on a path
	return o
}

// modeString renders the fopen-style mode a stream reports and #reopen replays.
// It is derived from the fmode rather than remembered, so an integer mode and
// the :flags option produce the same spelling as the equivalent mode string.
func (ms *ioModeSpec) modeString() string {
	var base string
	switch {
	case ms.appendMode:
		base = "a"
	case ms.trunc && ms.writable:
		base = "w"
	case ms.writable && !ms.readable:
		base = "w"
	default:
		base = "r"
	}
	if ms.readable && ms.writable {
		base += "+"
	}
	if ms.binmode {
		base += "b"
	}
	return base
}

// openFileSpec is rb_file_open_generic (file.c) for this VM's buffer-backed
// streams: it applies the open(2) flag set ms describes to path, and builds the
// IOObj whose buffer stands in for the descriptor.
//
// The flags decide, in MRI's order, what open(2) itself would do:
//   - O_CREAT|O_EXCL on an existing path is EEXIST — the whole of what the 'x'
//     mode flag and File::EXCL mean;
//   - no O_CREAT on a missing path is ENOENT;
//   - O_CREAT creates the file with perm (0666 before the umask when none was
//     given), so File.stat sees it before the first flush;
//   - O_TRUNC empties it.
//
// The access bits then set the halves the stream refuses: a read-only stream
// raises "not opened for writing" on write and a write-only one "not opened for
// reading" on read, and O_APPEND alone does not make a stream writable.
func openFileSpec(cls *RClass, p string, ms *ioModeSpec, perm int64, permGiven bool) *IOObj {
	o := &IOObj{cls: cls, isStr: true, path: p, openMode: ms.modeString()}
	st, statErr := os.Stat(p)
	exists := statErr == nil
	switch {
	case ms.create && ms.excl && exists:
		raise("Errno::EEXIST", "File exists @ rb_sysopen - %s", p)
	case !exists && !ms.create:
		raiseOpenErrno(statErr, p)
	}
	if exists && st.IsDir() && ms.writable {
		// open(2) refuses a directory for writing whatever the rest of the flags
		// say; opening one for reading succeeds, which is what File.open(dir) is.
		raise("Errno::EISDIR", "Is a directory @ rb_sysopen - %s", p)
	}
	if !permGiven {
		perm = 0o666
	}
	// Anything that is not a regular file is handled by the notRegular branch
	// below and by nothing else: truncating a fifo is meaningless, and probing it
	// for writability by opening it would BLOCK until a reader appeared — an open
	// that never returns, which is how an earlier wave's File.mkfifo cost this
	// project 55 examples. A directory would refuse both as well.
	special := exists && notRegular(p)
	switch {
	case special:
		// Nothing that is not a regular file can be read whole, because some of
		// them do not end: File.open("/dev/zero") allocated 83 GB here and killed a
		// CI runner before the open returned. A character device, a fifo, a socket
		// or a directory opens with an empty buffer instead, so the position
		// arithmetic works — which is all core/io/seek_spec.rb asks of /dev/zero —
		// and a read sees end-of-file rather than the machine going away.
		//
		// That reads see nothing is a limit of a buffer-backed IO rather than a
		// decision: see IOObj, whose whole model is the file's bytes in memory.
	case !exists:
		// O_CREAT: materialise the file now, as MRI's open does, so File.exist?
		// and File.stat see it (with its permissions) before any write is flushed.
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, os.FileMode(perm&0o7777))
		if err != nil {
			raiseOpenErrno(err, p)
		}
		_ = f.Close()
	case ms.trunc:
		if err := os.Truncate(p, 0); err != nil {
			raiseOpenErrno(err, p)
		}
	default:
		b, err := os.ReadFile(p)
		if err != nil {
			raiseOpenErrno(err, p)
		}
		o.buf = b
	}
	// A write-only stream must still be able to reopen the path for writing; a
	// read-only one must not, so a permission failure shows up at open, not at
	// close. os.ReadFile above already reported an unreadable file.
	if ms.writable && exists && !ms.trunc && !special {
		if err := writableCheck(p); err != nil {
			raiseOpenErrno(err, p)
		}
	}
	// The read cursor starts at 0 even in append mode: O_APPEND moves only WRITES
	// to the end (writeBytes does that), so `File.open(p, "a+").read` returns the
	// whole file, as it does in MRI, and `#pos` on a freshly opened "a" stream is
	// 0 rather than the file's size.
	o.writable = ms.writable
	o.rdClosed = !ms.readable
	o.wrClosed = !ms.writable
	o.appendMode = ms.appendMode
	o.rememberFile()
	return o
}

// fileRecvClass is the class a File.open / File.new call must instantiate: the
// receiver when it is a class (File itself, or a subclass), falling back to File.
func fileRecvClass(self object.Value, fallback *RClass) *RClass {
	if c, ok := self.(*RClass); ok {
		return c
	}
	return fallback
}

// writableCheck reports the error opening p for writing would give, without
// disturbing its contents — the permission failure MRI's open(2) raises at
// File.open time but a buffer-backed stream would otherwise only meet at flush.
func writableCheck(p string) error {
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// flock operations, the values File::LOCK_SH and friends carry. BSD and Linux
// agree on all four, so they are also what flock(2) is handed unchanged.
const (
	flockSH = 0x1
	flockEX = 0x2
	flockNB = 0x4
	flockUN = 0x8
)

// fileFlock is rb_file_flock (file.c). MRI flushes a writable stream first, then
// calls flock(2) in a loop: with LOCK_NB a refusal is `false`, and WITHOUT it the
// call is retried every 0.1 s — MRI polls here rather than blocking in the
// syscall, which is what makes the wait interruptible, and is why this VM's
// cooperative threads can reproduce it exactly (the wait is rb_thread_wait_for,
// so the waiting thread reports "sleep" and a Thread#kill reaches it).
//
// The descriptor is opened on demand: this VM's streams are buffer-backed and
// have no descriptor of their own, but an flock belongs to an open file
// description and cannot be faked, so a real one is held for as long as the lock
// is. LOCK_UN, and closing the stream, let it go.
func (vm *VM) fileFlock(o *IOObj, op int) object.Value {
	if o.closed {
		raise("IOError", "closed stream")
	}
	if o.writable {
		ioFlush(o)
	}
	if op&flockUN != 0 {
		if o.hasLockFd {
			if err := flockFn(o.lockFd, flockUN); err != nil {
				raiseFlockErrno(err, o.path)
			}
			o.releaseLockFd()
		}
		return object.IntValue(0)
	}
	fd, err := o.lockDescriptor()
	if err != nil {
		raiseOpenErrno(err, o.path)
	}
	for {
		err := flockFn(fd, op)
		if err == nil {
			return object.IntValue(0)
		}
		if !flockWouldBlock(err) {
			raiseFlockErrno(err, o.path)
		}
		if op&flockNB != 0 {
			return object.False
		}
		vm.threadWaitFor(100 * time.Millisecond)
		if o.closed {
			raise("IOError", "closed stream")
		}
	}
}

// lockDescriptor opens (once) the real descriptor this stream's flocks are taken
// on, and hands it back on every later call so the lock is upgraded or downgraded
// in place rather than taken twice.
func (o *IOObj) lockDescriptor() (int, error) {
	if o.hasLockFd {
		return o.lockFd, nil
	}
	fd, err := lockFdFn(o.path)
	if err != nil {
		return 0, err
	}
	o.lockFd, o.hasLockFd = fd, true
	return fd, nil
}

// releaseLockFd closes the descriptor lockDescriptor opened, which is itself what
// drops any lock still held on it.
func (o *IOObj) releaseLockFd() {
	if !o.hasLockFd {
		return
	}
	_ = closeFdFn(o.lockFd)
	o.lockFd, o.hasLockFd = 0, false
}

// flockWouldBlock reports the "someone else holds it" errors rb_file_flock
// retries on: EWOULDBLOCK/EAGAIN, and the EACCES some systems report instead.
// The list itself is per platform (flockAgainErrs), because not every target
// names all three — wasip1 has no EWOULDBLOCK at all.
func flockWouldBlock(err error) bool {
	for _, e := range flockAgainErrs {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// raiseFlockErrno reports a flock failure the way rb_syserr_fail_path does, naming
// the file. An unsupported platform reports ENOTSUP, which is what a system
// without flock(2) gives.
func raiseFlockErrno(err error, p string) {
	switch {
	case errIsErrno(err, "EBADF"):
		raise("Errno::EBADF", "Bad file descriptor @ rb_file_flock - %s", p)
	case errIsErrno(err, "EINVAL"):
		raise("Errno::EINVAL", "Invalid argument @ rb_file_flock - %s", p)
	}
	raise("Errno::ENOTSUP", "Operation not supported @ rb_file_flock - %s", p)
}

// raiseOpenErrno turns a Go open/read failure into the Errno MRI's rb_sysopen
// reports, message and all. Only the permission failure is distinguished:
// openFileSpec raises EEXIST and EISDIR itself, from the flags and the stat,
// before any of these calls can report them. Anything else falls back to ENOENT,
// which is what this code raised for every failure before.
func raiseOpenErrno(err error, p string) {
	if errors.Is(err, fs.ErrPermission) {
		raise("Errno::EACCES", "Permission denied @ rb_sysopen - %s", p)
	}
	raise("Errno::ENOENT", "No such file or directory @ rb_sysopen - %s", p)
}

// vmodeString reduces a File.open mode argument to the fopen-style base mode
// string openFileIO understands: an Integer (or #to_int object) is mapped through
// flagsToMode; a String is taken as-is (its ":enc" suffix is tolerated and later
// resolved for encoding); any other object is coerced with #to_str.
func (vm *VM) vmodeString(v object.Value) string {
	if i, ok := v.(object.Integer); ok {
		return flagsToMode(int64(i))
	}
	if s, ok := v.(*object.String); ok {
		return s.Str()
	}
	if vm.respondsToDynamic(v, "to_int") {
		return flagsToMode(vm.repeatLong(v))
	}
	if vm.respondsToDynamic(v, "to_str") {
		if s, ok := vm.send(v, "to_str", nil, nil).(*object.String); ok {
			return s.Str()
		}
	}
	raise("TypeError", "no implicit conversion of %s into String", classNameOf(v))
	return ""
}

// openFileIO opens path into a buffered, file-backed IOObj per mode (r/w/a, with
// an optional "+" making a read mode writable). The file's bytes are read into
// the buffer; writes accumulate there and are flushed back on flush/close.
func openFileIO(cls *RClass, p, mode string) *IOObj {
	if mode == "" {
		raise("ArgumentError", "invalid access mode %s", mode)
	}
	o := &IOObj{cls: cls, isStr: true, path: p, openMode: mode}
	switch mode[0] {
	case 'r':
		if notRegular(p) {
			// Nothing that is not a regular file can be read whole, because
			// some of them do not end: File.open("/dev/zero") allocated 83 GB
			// here and killed a CI runner before the open returned. A character
			// device, a fifo or a socket opens with an empty buffer instead, so
			// the position arithmetic works — which is all core/io/seek_spec.rb
			// asks of /dev/zero — and a read sees end-of-file rather than the
			// machine going away.
			//
			// That reads see nothing is a limit of a buffer-backed IO rather
			// than a decision: see IOObj, whose whole model is the file's bytes
			// in memory, and which is that way for stated reasons.
			o.writable = strings.Contains(mode, "+")
			break
		}
		b, err := os.ReadFile(p)
		if err != nil {
			raise("Errno::ENOENT", "No such file or directory @ rb_sysopen - %s", p)
		}
		o.buf, o.writable = b, strings.Contains(mode, "+")
	case 'w':
		o.writable = true // empty buffer; flush truncates the file
		// Materialise the (truncated) file on disk now, as MRI's O_CREAT|O_TRUNC
		// open does, so File.stat/chmod and friends see it before the first flush —
		// the buffered writes are still flushed back on flush/close.
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			raise("Errno::ENOENT", "No such file or directory @ rb_sysopen - %s", p)
		}
	case 'a':
		if notRegular(p) {
			o.writable = true // as above: nothing to append to that can be read
			break
		}
		b, err := os.ReadFile(p) // append to the existing content (or a new file)
		if err != nil {
			// O_APPEND carries O_CREAT in MRI's "a"/"a+" fmode (io.c
			// rb_io_fmode_oflags: FMODE_APPEND ⇒ O_CREAT|O_APPEND), so the file
			// exists on disk as soon as it is opened — `File.open(p, "a")` then
			// `File.exist?(p)` is true before any write. Materialise it now, as
			// the 'w' branch above does for O_CREAT|O_TRUNC.
			if werr := os.WriteFile(p, nil, 0o644); werr != nil {
				raise("Errno::ENOENT", "No such file or directory @ rb_sysopen - %s", p)
			}
		}
		o.buf, o.pos, o.writable = b, len(b), true
	default:
		raise("ArgumentError", "invalid access mode %s", mode)
	}
	// Enforce the mode's access half: a write-only ("w"/"a") stream raises on
	// read, a read-only ("r") stream raises on write, matching MRI. A "+" mode
	// permits both. Append modes ("a"/"a+") force every write to end-of-buffer.
	plus := strings.Contains(mode, "+")
	switch mode[0] {
	case 'w', 'a':
		o.rdClosed = !plus
		o.appendMode = mode[0] == 'a'
	case 'r':
		o.wrClosed = !plus
	}
	o.rememberFile()
	return o
}

// notRegular reports whether a path names something other than a regular file —
// a device, a fifo, a socket. A path that does not exist is not one of those:
// the caller raises ENOENT for it, and answering true here would swallow that.
func notRegular(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.Mode().IsRegular()
}

// ioFlush writes a writable file stream's buffer back to disk.
//
// The write happens at flush rather than at open, which is where this model
// differs from a descriptor: in MRI the permission to write was granted when the
// file was opened, and a later chmod — even the `File.new(path, "w", 0444)` that
// creates a read-only file and then writes through the descriptor it returns —
// cannot take it back. Reopening the path would, so a flush that is refused for
// permission puts the owner-write bit back for the length of the write and
// restores the file's mode afterwards. That is the descriptor's grant, replayed;
// it never widens a file this stream was not already entitled to write.
//
// Only PENDING bytes are written (#969). The buffer also holds what the file
// contained at open, plus any bytes #ungetc pushed back, and neither belongs on
// disk: MRI's io_fflush with an empty write buffer writes nothing. Before this
// gate, a stream opened "r+" or "a" and closed untouched put its open-time
// snapshot back over another writer's bytes, and re-created a file unlinked
// while it was open. The pending ranges (o.dirty) stand in for fptr->wbuf, and
// every write into the buffer that must reach the disk records one
// (writeBytes, and #pwrite's buffer fallback); opens that truncate do so on
// disk at once and need no flush.
func ioFlush(o *IOObj) {
	if !o.writable || o.path == "" || !o.pending() {
		return
	}
	content := o.diskBytes() // never the bytes #ungetc pushed back (#974)
	// Only the ranges this stream wrote, at their offsets (io_dirty.go): the
	// rest of the file may be another writer's by now (#974).
	defer func() { o.dirty = o.dirty[:0] }()
	err := o.writeDirty(content)
	if err == nil {
		return
	}
	if errors.Is(err, fs.ErrPermission) {
		err = withOwnerWrite(o.path, o.ident, err, func() error { return o.writeDirty(content) })
	}
	// A path that no longer names the opened file is left alone, and the bytes
	// stay in the buffer: MRI's go to the orphaned inode (io_identity.go).
	if err != nil && !errors.Is(err, errNotTheOpenedFile) {
		raiseFlushErr(err, o.path)
	}
}

// trackOpenFile records a writable, path-backed stream so interpreter teardown
// can flush it (flushOpenFiles). A stream with nothing to lose — no path, or not
// writable — is not recorded, which keeps IO.foreach and ARGF (both read-only,
// and both deliberately absent from the call sites) out of the slice and keeps a
// program that reads thousands of files from retaining their buffers.
//
// Call it wherever a writable path-backed stream becomes visible to Ruby. There
// are FIVE such sites: File.new/File.open (openFileArgs), IO.sysopen, IO#reopen,
// IO#pwrite, and ioAdoptDescriptor — the last reached by IO.new(fd), IO.for_fd
// and File.new(fd), which build a SECOND IOObj over a descriptor and are the
// door this mechanism was missing when it was first written with four.
// TestEveryWayToGetAWritableFileFlushesAtShutdown covers them one by one, and the
// differential in the pull request found the fifth, because a mechanism wired at
// only some of its doors is this repository's commonest defect shape.
func (vm *VM) trackOpenFile(o *IOObj) {
	if o == nil || o.path == "" || !o.writable {
		return
	}
	for _, p := range vm.openFiles {
		if p == o { // idempotent: #pwrite and #reopen can land on a tracked stream
			return
		}
	}
	// Compact at the growth point: the filter is O(n) exactly when append would
	// have copied O(n) anyway, so tracking stays amortised O(1) while the slice
	// cannot outgrow the set of streams open at once by more than one step.
	if len(vm.openFiles) == cap(vm.openFiles) {
		live := vm.openFiles[:0]
		for _, p := range vm.openFiles {
			if !p.closed {
				live = append(live, p)
			}
		}
		vm.openFiles = live
	}
	vm.openFiles = append(vm.openFiles, o)
}

// flushOpenFiles flushes every tracked stream still open, which is what MRI's
// shutdown does by closing every IO (see openFiles). It runs at the end of
// runAtExit — AFTER the handlers, as MRI's rb_ec_teardown runs
// rb_ec_exec_end_proc before rb_objspace_call_finalizer, so a file an at_exit
// handler itself wrote reaches disk too — and NOT at all under Kernel#exit! /
// Process.exit!, whose _exit(2) skips the handlers and the flush alike.
//
// ⛔ A TEARDOWN FLUSH MUST NOT RAISE, and getting that wrong is how this
// function was first written. ioFlush re-opens the path (see its comment: a
// buffer-backed stream has no descriptor), so it can fail where MRI's fflush on
// a live fd cannot — most ordinarily when the directory has been removed under
// the stream:
//
//	Dir.mktmpdir { |d| IO.for_fd(File.open(File.join(d, "f"), "w").fileno, "w").write("foo") }
//
// The block's exit deletes the directory, so the flush that follows gets ENOENT.
// Raising it turned that clean program into `Errno::ENOENT @ rb_sysopen`, which
// is what TestIOForFd and TestIOForFdModeCompat caught. MRI's shutdown ignores a
// failing fflush (rb_io_fptr_finalize keeps no error), and at teardown there is
// no longer anyone who could rescue one, so a Ruby error here is swallowed and
// the remaining streams are still attempted.
//
// What that COSTS is stated rather than hidden: a stream whose path can no
// longer be written loses its bytes, where MRI — holding a descriptor to an
// unlinked file — would still write them. That is the buffer-backed model's own
// limit (IOObj), not a decision taken here.
func (vm *VM) flushOpenFiles() {
	files := vm.openFiles
	vm.openFiles = nil
	for _, o := range files {
		if o.closed || !o.writable || !o.pending() {
			continue
		}
		vm.flushOneAtTeardown(o)
	}
}

func (vm *VM) flushOneAtTeardown(o *IOObj) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(RubyError); ok {
				return // see flushOpenFiles: teardown reports nothing, as MRI does
			}
			panic(r) // a broken VM invariant stays loud
		}
	}()
	ioFlush(o)
}

// curStdout / curStderr / curStdin return the IO currently bound to the global,
// falling back to the raw VM writer when a host rebinds it to a non-IO value.
//
// These answer an *IOObj, so they are for the callers that genuinely need a
// stream OBJECT (Rack's rack.errors, Puma's log sink, an ARGF delegate). They are
// NOT the way to emit output: $stdout and $stderr are duck-typed in MRI and hold
// any object answering #write (see stdoutValue / stderrValue below), so a write
// dispatched off an *IOObj obtained here silently ignores such a binding. Emit
// through ioWrite / ioWritev / writeWarningStr instead.
func (vm *VM) curStdout() *IOObj { return vm.curIO("$stdout", vm.out, "STDOUT") }
func (vm *VM) curStderr() *IOObj { return vm.curIO("$stderr", vm.errOut, "STDERR") }

func (vm *VM) curIO(global string, w io.Writer, label string) *IOObj {
	if o, ok := vm.globals[global].(*IOObj); ok {
		return o
	}
	return &IOObj{cls: vm.consts["IO"].(*RClass), w: w, label: label}
}

// stdoutValue and stderrValue answer the OBJECT $stdout / $stderr is bound to —
// io.c's rb_ractor_stdout / rb_ractor_stderr, read by stdout_getter (io.c:9222)
// and stderr_getter (io.c:9236) at v3_4_0. That object need not be an IO, and in
// general promises exactly one method: the setters stdout_setter (io.c:9215) and
// stderr_setter (io.c:9228) both begin
//
//	must_respond_to(id_write, val, id);
//
// which admits ANY object answering #write and rejects the rest with
//
//	TypeError: $stderr must have write method, Mute given
//
// So the standard streams are duck-typed at the language level, and every write
// below dispatches #write rather than assuming a stream object.
func (vm *VM) stdoutValue() object.Value { return vm.stdSink("$stdout", vm.curStdout) }
func (vm *VM) stderrValue() object.Value { return vm.stdSink("$stderr", vm.curStderr) }

// stdSink resolves one of the two output globals to the object a write should be
// dispatched to, with one non-MRI fallback: a value that does NOT answer #write
// resolves to the underlying stream instead. MRI cannot reach that state through
// assignment (must_respond_to refuses), but it can be reached by removing the
// method afterwards — `$stdout = o; class << o; undef_method :write; end` — where
// MRI raises NoMethodError and rbgo keeps writing, so a Go host embedding the VM
// is not killed by a program mutating its own stream. That is an implementation
// choice, not a differential case.
func (vm *VM) stdSink(global string, fallback func() *IOObj) object.Value {
	if v, ok := vm.globals[global]; ok && v != nil && vm.respondsToDynamic(v, "write") {
		return v
	}
	return fallback()
}

// ioWrite is io.c's rb_io_write (v3_4_0, io.c:2296) — in full:
//
//	VALUE rb_io_write(VALUE io, VALUE str) { return rb_funcallv(io, id_write, 1, &str); }
//
// It is UNCONDITIONALLY a dynamic #write send. There is no fast path for a real
// IO at this level, and no caller of it chooses one: the fast path lives one
// level DOWN, inside IO#write's own C body (io_writev, io.c:2220), which is
// reached only because method lookup on a real IO lands there — and io_writev
// itself ends in `rb_funcallv(io, id_write, argc, argv)` the moment
// rb_io_check_io reports the receiver is not an IO ("port is not IO, call write
// method for it", io.c:2231). That is why this, and not a test at each call site,
// is where rbgo dispatches: the rule has exactly one home.
func (vm *VM) ioWrite(sink object.Value, s string) {
	vm.send(sink, "write", []object.Value{object.NewString(s)}, nil)
}

// ioWritev is io.c's rb_io_writev (v3_4_0, io.c:2302), the multi-piece form that
// rb_io_puts (io.c:8959) and rb_p_write (io.c:9018) use. The piece count is
// OBSERVABLE to a duck-typed stream, and MRI splits on the receiver's #write
// ARITY, not on the piece count alone:
//
//	if (argc > 1 && rb_obj_method_arity(io, id_write) == 1) { … one call per piece … }
//	return rb_funcallv(io, id_write, argc, argv);
//
// So `puts "hi"` on a `def write(*a)` stream sees write("hi", "\n") — TWO
// arguments — while a `def write(x)` stream sees write("hi") then write("\n").
// Joining the pieces into one "hi\n" argument, as this file used to, is visible
// to any stream that records what it was handed.
//
// It takes at least one piece, and deliberately carries no guard for zero: MRI's
// rb_io_writev is never reached with argc 0 either (rb_io_puts always builds n >= 1,
// and its no-argument case goes through rb_io_write), so a guard here would be a
// branch no test could reach honestly.
func (vm *VM) ioWritev(sink object.Value, strs ...string) {
	if len(strs) > 1 && vm.writeArityIsOne(sink) {
		vm.warnOutdatedWrite(sink)
		for _, s := range strs {
			vm.ioWrite(sink, s)
		}
		return
	}
	args := make([]object.Value, len(strs))
	for i, s := range strs {
		args[i] = object.NewString(s)
	}
	vm.send(sink, "write", args, nil)
}

// writeArityIsOne reports whether sink's #write takes exactly one argument —
// rb_obj_method_arity(io, id_write) == 1 in rb_io_writev. A splat or an optional
// parameter gives a negative arity, which is not "one", so only a strictly
// single-argument #write triggers the split.
func (vm *VM) writeArityIsOne(sink object.Value) bool {
	m := vm.findMethod(sink, "write")
	return m != nil && methodArity(m) == 1
}

// warnOutdatedWrite emits rb_io_writev's deprecation notice (io.c:2306-2315) for
// a stream whose #write accepts only one argument. Its gates are MRI's three:
//
//   - the receiver is not the current $stderr — warning ABOUT $stderr would
//     re-enter the stream being complained about;
//   - $VERBOSE is TRUE: rb_category_warning "reports only in verbose mode"
//     (error.c:420, RTEST(ruby_verbose)), so a false $VERBOSE is not enough,
//     unlike rb_warn's !NIL_P test;
//   - the :deprecated category is enabled, which it is NOT by default in Ruby 3+,
//     which is why this line is almost never seen.
//
// The separator names how #write was reached: '.' with the OBJECT itself when it
// lives on the object's singleton, '#' with the class otherwise
// (RCLASS_SINGLETON_P(klass) ? (klass = io, '.') : '#').
//
// The name is rendered with INSPECT, not #to_s. The directive is `%+"PRIsVALUE"`
// and the '+' flag means rb_inspect, which is observable: an object carrying
// @marker and its own #to_s is named `#<Object:0x… @marker=42>` by MRI, not by
// whatever that #to_s returns. Measured — the first version of this function used
// #to_s and printed the overridden value.
func (vm *VM) warnOutdatedWrite(sink object.Value) {
	if sink == vm.stderrValue() || !vm.warningEnabled() {
		return
	}
	if !vm.send(vm.consts["Warning"], "[]", []object.Value{object.SymVal("deprecated")}, nil).Truthy() {
		return
	}
	name, sep := vm.moduleToSStr(vm.classOf(sink)), "#"
	if sc := vm.objSingleton(sink); sc != nil && lookupMethod(sc, "write") != nil {
		name, sep = vm.pInspect(sink), "."
	}
	vm.writeWarningStr(vm.warnUplevelPrefix(0) + name + sep +
		"write is outdated interface which accepts just one argument\n")
}

// writeWarningStr is error.c's rb_write_warning_str (v3_4_0, error.c:374):
//
//	static void rb_write_warning_str(VALUE str) { rb_warning_warn(rb_mWarning, str); }
//
// and rb_warning_warn (error.c:341) is `rb_funcallv(mod, id_warn, 1, &str)` — a
// DYNAMIC send of Warning.warn. Every interpreter-generated warning ends here:
// rb_warn (error.c:466), rb_warning (:497), rb_enc_warn (:489), rb_compile_warn
// and rb_warn_deprecated all funnel through it. Two consequences follow, and
// rbgo used to get both wrong by writing to curStderr() directly:
//
//   - a program that overrides Warning.warn intercepts rbgo's OWN warnings, not
//     just the ones Kernel#warn raised;
//   - $stderr is reached only by the DEFAULT Warning.warn, whose body is
//     `$stderr.write(message)` — an ordinary send, so a $stderr that merely
//     answers #write collects the warning.
//
// This is the single dispatch point for internal warnings, one level above
// $stderr, so the duck-typing rule is stated once here instead of at each
// emitter. A StringIO test double cannot witness either consequence: a StringIO
// IS an *IOObj in rbgo, so it satisfied the old type assertion and collected the
// warning either way.
func (vm *VM) writeWarningStr(msg string) {
	vm.warningWarn(object.NewString(msg), object.NilV)
}

// warningWarn performs the Warning.warn call itself, applying error.c
// rb_warn_category's arity rule (error.c:355): rb_warning_warn_arity() asks how
// many arguments the CURRENT Warning.warn takes, and a one-argument override is
// called WITHOUT the category keyword, so `def Warning.warn(message)` is never
// handed an argument it cannot accept.
func (vm *VM) warningWarn(msg *object.String, category object.Value) object.Value {
	w := vm.consts["Warning"]
	if m := vm.resolveClassMethod(w.(*RClass), "warn"); m != nil && methodArity(m) == 1 {
		return vm.send(w, "warn", []object.Value{msg}, nil)
	}
	kw := object.NewHash()
	kw.Set(object.SymVal("category"), category)
	return vm.send(w, "warn", []object.Value{msg, kw}, nil)
}

// ioWriteAll writes every argument to o and returns the total byte count, the
// shared core of IO#write and IO#write_nonblock. Each argument is coerced to a
// String (rb_obj_as_string / #to_s); an all-empty write returns 0 before any
// closed/writable check (io.c io_write returns before rb_io_check_writable when
// the string is empty), so writing "" to a read-only or closed stream does not
// raise, while a non-empty write does. A non-BINARY external encoding transcodes
// each argument (ioWriteEncode).
func (vm *VM) ioWriteAll(o *IOObj, args []object.Value) int64 {
	strs := make([]*object.String, len(args))
	empty := true
	for i, a := range args {
		s := vm.asWriteString(a)
		strs[i] = s
		if len(s.Bytes()) != 0 {
			empty = false
		}
	}
	if empty {
		return 0
	}
	ioCheckOpen(o)
	n := 0
	for _, s := range strs {
		n += o.writeBytes(o.newlineConv(vm.ioWriteEncode(o, s)))
	}
	return int64(n)
}

// asWriteString coerces a value to the String IO#write should write, following
// rb_obj_as_string: a String is returned unchanged (never re-coerced, so a
// frozen argument stays untouched); anything else is sent #to_s, with a
// non-String result falling back to the object's default string form.
func (vm *VM) asWriteString(v object.Value) *object.String {
	if s, ok := v.(*object.String); ok {
		return s
	}
	if s, ok := vm.send(v, "to_s", nil, nil).(*object.String); ok {
		return s
	}
	return object.NewString(v.ToS())
}

// ioWriteEncode returns the bytes a write of s should place on the stream,
// applying MRI's write conversion (io.c do_writeconv / make_writeconv): when the
// stream has an explicit external encoding that is not BINARY, each written
// String is transcoded from its own encoding to that external encoding
// (rb_str_encode), so unrepresentable characters raise
// Encoding::UndefinedConversionError / InvalidByteSequenceError. A stream with
// no explicit external encoding, a BINARY one, or a StringIO (whose bytes stay
// in the backing String's encoding) writes the argument's bytes unchanged. The
// argument String is never mutated — the conversion produces a new String.
func (vm *VM) ioWriteEncode(o *IOObj, s *object.String) []byte {
	ext := o.extEnc
	if ext == "" || ext == "ASCII-8BIT" || ext == "BINARY" || ioIsStringIO(o) {
		return s.Bytes()
	}
	if s.EncName() == ext {
		return s.Bytes()
	}
	return vm.stringEncode(s, []object.Value{object.NewString(ext)}).Bytes()
}

// defIOWrite defines the writing half of the IO protocol on cls (shared by IO
// and StringIO).
func defIOWrite(cls *RClass) {
	cls.define("write", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		return object.IntValue(vm.ioWriteAll(self.(*IOObj), args))
	})
	cls.define("<<", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckOpen(o)
		o.writeStr(vm.displayStr(args[0]))
		return self
	})
	cls.define("print", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckOpen(o)
		// With no arguments, #print writes $_ (the last line read). Multiple
		// arguments are separated by the output field separator $, (when set) and
		// the whole is terminated by the output record separator $\ (when set).
		if len(args) == 0 {
			if lastLine := vm.gvar("$_"); !object.IsNil(lastLine) {
				o.writeStr(vm.displayStr(lastLine))
			}
		} else {
			ofs, ofsSet := vm.optStrGlobal("$,")
			for i, a := range args {
				if i > 0 && ofsSet {
					o.writeStr(ofs)
				}
				o.writeStr(vm.displayStr(a))
			}
		}
		if ors, ok := vm.optStrGlobal("$\\"); ok {
			o.writeStr(ors)
		}
		return object.NilV
	})
	cls.define("puts", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		ioCheckOpen(self.(*IOObj))
		vm.ioPuts(self, args)
		return object.NilV
	})
	cls.define("printf", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckOpen(o)
		if len(args) == 0 {
			raise("ArgumentError", "wrong number of arguments (given 0, expected 1+)")
		}
		// rb_io_printf: the format is coerced with StringValue (#to_str).
		o.writeStr(vm.formatString(string(vm.strToStr(args[0])), args[1:]))
		return object.NilV
	})
	cls.define("putc", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckOpen(o)
		// rb_io_putc: a String yields its first character; anything else is coerced
		// with NUM2CHR (#to_int, then the low byte), so nil/false/true raise
		// TypeError. The single-character String is written through #write (so a
		// subclass' or mock's #write observes it), and the original argument returns.
		var ch []byte
		if s, ok := args[0].(*object.String); ok {
			if b := s.Bytes(); len(b) > 0 {
				_, sz := utf8.DecodeRune(b)
				ch = b[:sz]
			}
		} else {
			ch = []byte{byte(vm.toIntCoerce(args[0]))}
		}
		vm.send(self, "write", []object.Value{object.NewStringBytes(ch)}, nil)
		return args[0]
	})
	cls.define("flush", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioClosedRealIO(o) // MRI: IO#flush raises on a closed stream; StringIO#flush does not
		ioFlush(o)
		o.unreadPushback(true) // rb_io_flush_raw: io_unread when readable (#974)
		return self
	})
	cls.define("fsync", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		ioClosedRealIO(self.(*IOObj)) // as flush: real IO raises on close, StringIO does not
		return object.IntValue(0)
	})
	// IO#advise(advice, offset = 0, len = 0) (rb_io_advise + advice_arg_check in
	// io.c). rbgo has no posix_fadvise, so like MRI on a platform without it the
	// call is a validated no-op returning nil. Argument checks, in MRI's order:
	// a non-Symbol advice raises TypeError; an unrecognized one NotImplementedError
	// "Unsupported advice: :sym"; a closed stream IOError; then offset and len are
	// coerced as off_t (a non-Integer raises TypeError, a too-large Bignum
	// RangeError).
	cls.define("advise", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		if len(args) < 1 || len(args) > 3 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 1..3)", len(args))
		}
		sym, ok := args[0].(object.Symbol)
		if !ok {
			raise("TypeError", "advice must be a Symbol")
		}
		switch string(sym) {
		case "normal", "sequential", "random", "willneed", "dontneed", "noreuse":
			// recognized advice types (io.c io_advise_sym_to_const)
		default:
			raise("NotImplementedError", "Unsupported advice: %s", args[0].Inspect())
		}
		ioClosedRealIO(self.(*IOObj))
		if len(args) > 1 && !object.IsNil(args[1]) {
			vm.ioOfftArg(args[1]) // offset: coerced for its TypeError/RangeError checks
		}
		if len(args) > 2 && !object.IsNil(args[2]) {
			vm.ioOfftArg(args[2]) // len: likewise
		}
		return object.NilV
	})
	// These sync/sync= entries serve a real IO; StringIO overrides both in
	// defStringIOExtra (its #sync is always true), so the closed-stream guard here
	// only ever fires for a real IO/File, which MRI makes raise IOError.
	cls.define("sync", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioClosedRealIO(o)
		return object.Bool(o.sync)
	})
	cls.define("sync=", func(_ *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioClosedRealIO(o)
		o.sync = args[0].Truthy()
		return args[0]
	})
	cls.define("close", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioFlush(o)
		o.pipeEndClosed()
		o.releaseLockFd() // close(2) drops any flock this stream still holds
		o.unpin()
		o.closed = true
		return object.NilV
	})
	cls.define("closed?", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.Bool(self.(*IOObj).closed)
	})
	cls.define("tty?", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		ioClosedRealIO(self.(*IOObj)) // real IO raises on a closed stream; StringIO does not
		return object.Bool(false)
	})
	// #isatty is a true alias of #tty?, as in MRI.
	defineBuiltinSecondName(cls, "isatty", "tty?")
	// IO#binmode marks the stream binary (#binmode? true) and, as MRI's
	// rb_io_ascii8bit_binmode does, sets the external encoding to ASCII-8BIT and
	// clears the internal encoding.
	cls.define("binmode", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		o.binmode = true
		o.extEnc, o.intEnc = "ASCII-8BIT", ""
		return self
	})

	// external_encoding: the stream's external encoding — the one set explicitly
	// (at creation or via #set_encoding), else Encoding.default_external.
	cls.define("external_encoding", func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.extEnc != "" {
			if e, ok := vm.findEncoding(o.extEnc); ok {
				return e
			}
		}
		// rb_io_external_encoding: with no converter and no encoding recorded, a
		// WRITABLE stream reports nil, while a readable one falls back to
		// Encoding.default_external (io_read_encoding). Once #set_encoding has
		// resolved the pair (encSet) the empty name IS the answer; otherwise the
		// open-time resolution is reproduced lazily, and a default internal
		// encoding is what would have forced a converter into place.
		if ioFmodeWritable(o) && (o.encSet || object.IsNil(vm.send(vm.cEncoding, "default_internal", nil, nil))) {
			return object.NilV
		}
		return vm.send(vm.cEncoding, "default_external", nil, nil)
	})
	// internal_encoding: the encoding reads are transcoded to, or nil when none.
	cls.define("internal_encoding", func(vm *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.intEnc != "" {
			if e, ok := vm.findEncoding(o.intEnc); ok {
				return e
			}
		}
		return object.NilV
	})
	// set_encoding(ext, int = nil): set the external (and optional internal)
	// encoding. ext may be an Encoding, an encoding name, or a combined
	// "external:internal" string; a nil argument clears that side. Returns self.
	cls.define("set_encoding", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		// A trailing Hash carries econv options (invalid:/replace:/…), not an
		// encoding, so it is separated before the 1..2 arity is checked
		// (rb_scan_args "11:").
		pos, _ := splitIOOpts(args)
		if len(pos) < 1 || len(pos) > 2 {
			raise("ArgumentError", "wrong number of arguments (given %d, expected 1..2)", len(pos))
		}
		ext, intn, intState := "", "", encUnset
		if !object.IsNil(pos[0]) {
			// A single String — or a non-Encoding coerced via #to_str
			// (rb_check_string_type) — of the form "ext:int" names both encodings;
			// otherwise the first argument is one external encoding.
			s, isStr := pos[0].(*object.String)
			if !isStr {
				if _, isEnc := pos[0].(*encodingObj); !isEnc && vm.respondsToDynamic(pos[0], "to_str") {
					s, isStr = vm.send(pos[0], "to_str", nil, nil).(*object.String)
				}
			}
			switch {
			case !isStr:
				ext = vm.encodingArg(pos[0]).name
			case strings.IndexByte(s.Str(), ':') >= 0 && len(pos) == 1:
				i := strings.IndexByte(s.Str(), ':')
				ext = vm.lookupEncodingName(s.Str()[:i]).name
				intn, intState = vm.lookupEncodingName(s.Str()[i+1:]).name, encNamed
			default:
				ext = vm.lookupEncodingName(s.Str()).name
			}
		}
		if len(pos) > 1 && !object.IsNil(pos[1]) {
			intn, intState = vm.encodingArg(pos[1]).name, encNamed
		}
		// io_encoding_set: an internal encoding equal to the external one means no
		// transcoding, so the internal encoding is dropped (enc2 = NULL).
		if intState == encNamed && intn == ext {
			intn, intState = "", encNone
		}
		// The one call io_encoding_set makes for every shape of argument. An
		// external encoding named ALONE still picks up Encoding.default_internal —
		// `io.set_encoding Encoding::IBM866` under default_internal = UTF-8 leaves
		// the stream transcoding IBM866 to UTF-8 — which is why this does not stop
		// at recording the external name.
		o.extEnc, o.intEnc = vm.ioExtIntToEncs(ext, intn, intState)
		o.encSet = true
		return self
	})
}

// The three states MRI's rb_io_ext_int_to_encs distinguishes for its `intern`
// argument. C spells them as a NULL pointer, the Qnil VALUE cast to
// rb_encoding*, and a real encoding; Go needs a tag beside the name because ""
// cannot stand for two different things.
const (
	encUnset = iota // NULL  — no internal encoding named; Encoding.default_internal applies
	encNone         // Qnil  — an internal encoding explicitly refused (nil / "-"): no transcoding
	encNamed        // a real encoding was named
)

// ioExtIntToEncs is io.c rb_io_ext_int_to_encs, the one place MRI turns a
// (named external, named internal) pair into the two encodings it stores on a
// stream — fptr->encs.enc and fptr->encs.enc2. It is reached from
// rb_io_extract_modeenc (open time, with both arguments NULL, which is what
// snapshots the defaults), from parse_mode_enc (a mode string's ":ext:int"
// suffix), from rb_io_extract_encoding_option (the :encoding /
// :external_encoding / :internal_encoding options) and from io_encoding_set
// (#set_encoding).
//
// ext is "" when no external encoding was named; intn/intState carry the
// tri-state above. The result is the pair rbgo records on the stream: the
// external encoding name and the internal one, each "" where MRI leaves the
// corresponding field NULL.
//
// The C takes a further fmode argument, used only for FMODE_SETENC_BY_BOM (a
// "BOM|" mode prefix keeps the pair even when the two encodings match). rbgo
// strips that prefix during name lookup and never carries the flag this far, so
// the parameter would have no caller and is not reproduced.
//
// Two rules in the C carry all the behaviour the specs pin down:
//
//   - an ASCII-8BIT external encoding drops the internal one outright, because
//     bytes need no transcoding;
//   - when the external encoding was DEFAULTED and no internal encoding
//     survives, MRI records NOTHING (enc == enc2 == NULL) rather than the
//     default's name, so the stream keeps following Encoding.default_external as
//     it changes. Every other resolution FREEZES the pair, which is why a stream
//     opened while default_internal is set reports that internal encoding for
//     ever after.
func (vm *VM) ioExtIntToEncs(ext string, intn string, intState int) (extOut, intOut string) {
	defaultExt := false
	if ext == "" {
		if vm.defExternalEnc != nil {
			ext = vm.defExternalEnc.name
		}
		defaultExt = true
	}
	if ext == "ASCII-8BIT" {
		// If external is ASCII-8BIT, no transcoding.
		intn, intState = "", encUnset
	} else if intState == encUnset && vm.defInternalEnc != nil {
		intn, intState = vm.defInternalEnc.name, encNamed
	}
	if intState != encNamed || intn == ext {
		// No internal encoding => use external + no transcoding.
		if defaultExt && intn != ext {
			return "", ""
		}
		return ext, ""
	}
	return ext, intn
}

// ioFmodeWritable reports MRI's FMODE_WRITABLE for a stream: a file opened for
// writing, a pipe write end, or one of the writer-backed standard streams
// ($stdout / $stderr, whose bytes go straight to an io.Writer). It is the
// predicate rb_io_external_encoding branches on, and is deliberately not
// o.wrClosed: a pipe READ end leaves that false while being read-only.
func ioFmodeWritable(o *IOObj) bool { return o.writable || o.w != nil }

// ioReadEnc returns the (external, internal) encoding names in effect for a
// whole-stream read: io.c io_input_encoding over io_read_encoding.
//
// Only the EXTERNAL side falls back to a default, and only to
// Encoding.default_external — that is the whole of io_read_encoding, which
// answers fptr->encs.enc when it is set and rb_default_external_encoding()
// when it is NULL. The internal side has no such fallback: MRI resolves
// Encoding.default_internal ONCE, when the stream is opened or #set_encoding is
// called (rb_io_ext_int_to_encs), so a read never re-consults it and a default
// changed after the open cannot start transcoding a stream that was not already
// doing it.
//
// A BINARY external encoding — or an internal equal to the external —
// suppresses transcoding (rb_io_ext_int_to_encs leaves enc2 NULL), so the
// returned internal name is "".
func (vm *VM) ioReadEnc(o *IOObj) (ext, intn string) {
	ext = o.extEnc
	if ext == "" && vm.defExternalEnc != nil {
		ext = vm.defExternalEnc.name
	}
	intn = o.intEnc
	if ext == "ASCII-8BIT" || intn == ext {
		intn = ""
	}
	return ext, intn
}

// stripBOMPrefix removes a leading "BOM|" marker (case-insensitive) from an
// encoding name. MRI's rb_io_extract_encoding_option treats "BOM|UTF-8" as the
// UTF-8 encoding plus a byte-order-mark flag; for name resolution only the
// encoding part matters (io.c parse_mode_enc / rb_econv_prepare_options).
func stripBOMPrefix(name string) string {
	if len(name) >= 4 && strings.EqualFold(name[:4], "bom|") {
		return name[4:]
	}
	return name
}

// encPairFromArgs resolves an (external, internal) encoding-name pair from the
// positional encoding arguments accepted by IO.pipe (and IO.new's ext/int form):
// the first positional may be an Encoding, an encoding name, a combined
// "ext:int" name, or an object answering #to_str; the second, when present,
// names the internal encoding. A leading "BOM|" marker on a name is stripped.
// Unset sides come back as "". io.c: rb_io_extract_modeenc / io_extract_encoding.
func (vm *VM) encPairFromArgs(pos []object.Value) (ext, intn string) {
	if len(pos) >= 1 && !object.IsNil(pos[0]) {
		s, isStr := pos[0].(*object.String)
		if !isStr {
			if _, isEnc := pos[0].(*encodingObj); !isEnc && vm.respondsToDynamic(pos[0], "to_str") {
				s, isStr = vm.send(pos[0], "to_str", nil, nil).(*object.String)
			}
		}
		if isStr {
			name := stripBOMPrefix(s.Str())
			// "ext:int" names both sides, but only when a single positional was
			// given — a separate internal argument takes precedence.
			if i := strings.IndexByte(name, ':'); i >= 0 && (len(pos) < 2 || object.IsNil(pos[1])) {
				ext = vm.lookupEncodingName(name[:i]).name
				intn = vm.lookupEncodingName(name[i+1:]).name
			} else {
				ext = vm.lookupEncodingName(name).name
			}
		} else {
			ext = vm.encodingArg(pos[0]).name
		}
	}
	if len(pos) >= 2 && !object.IsNil(pos[1]) {
		intn = vm.encodingArg(pos[1]).name
	}
	return ext, intn
}

// ioDecodeRead builds the String a whole-stream read (or a gets-family line)
// returns from raw external bytes: when an internal encoding is in effect the
// bytes are transcoded external→internal and tagged with it; otherwise they are
// tagged with the external encoding unchanged (io.c io_enc_str).
func (vm *VM) ioDecodeRead(o *IOObj, data []byte) *object.String {
	ext, intn := vm.ioReadEnc(o)
	b := append([]byte(nil), data...)
	if intn == "" {
		return object.NewStringBytesEnc(b, ext)
	}
	// Pure-ASCII content is byte-identical across ASCII-compatible encodings, so it
	// is simply retagged with the internal encoding — no converter needed (this is
	// how MRI transcodes e.g. IBM866→UTF-8 for an ASCII line).
	if asciiOnly(b) && vm.encAsciiCompat(ext) && vm.encAsciiCompat(intn) {
		return object.NewStringBytesEnc(b, intn)
	}
	src := object.NewStringBytesEnc(b, ext)
	return vm.stringEncode(src, []object.Value{object.NewString(intn)})
}

// defStringIORead defines the reading half of the protocol, plus the cursor and
// content methods, on StringIO.
func defStringIORead(cls *RClass) {
	cls.define("string", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.strNil { // backing string dropped (StringIO.open after its block)
			return object.NilV
		}
		if o.strObj != nil { // return the backing object itself, kept in sync
			o.syncStr()
			return o.strObj
		}
		if o.cls != nil && o.cls.name == "StringIO" { // bare-allocated, not yet initialised
			raise("IOError", "uninitialized stream")
		}
		return object.NewString(string(o.buf))
	})
	cls.define("length", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.IntValue(int64(len(self.(*IOObj).buf)))
	})
	// #size is a true alias of #length (identical UnboundMethod), as in MRI.
	defineBuiltinSecondName(cls, "size", "length")
	cls.define("eof?", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckReadable(o) // MRI: eof? raises on a closed or non-readable stream
		o.pipeRefresh()
		return object.Bool(o.pos >= len(o.buf))
	})
	// #eof is a true alias of #eof?, as in MRI.
	defineBuiltinSecondName(cls, "eof", "eof?")
	cls.define("pos", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		// A real IO/File raises on a closed stream; StringIO#pos tolerates it (MRI).
		if o.closed && !ioIsStringIO(o) {
			raise("IOError", "closed stream")
		}
		// rb_io_tell: the descriptor's offset minus what the read buffer still
		// holds, pushback included — negative when more was pushed back than read.
		return object.IntValue(int64(o.tellPos()))
	})
	// #tell is a true alias of #pos, as in MRI.
	defineBuiltinSecondName(cls, "tell", "pos")
	cls.define("pos=", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed && !ioIsStringIO(o) { // real IO/File raises; StringIO tolerates it
			raise("IOError", "closed stream")
		}
		n := vm.ioOfftArg(args[0])
		if n < 0 {
			raise("Errno::EINVAL", "Invalid argument")
		}
		o.unreadPushback(true) // io_seek → flush_before_seek → io_unread (#974)
		o.pos, o.fdAt = n, n
		return args[0]
	})
	cls.define("seek", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		if o.closed {
			raise("IOError", "closed stream")
		}
		amount := vm.ioOfftArg(args[0])
		whence := 0
		if len(args) > 1 {
			// IO#seek accepts the :SET/:CUR/:END whence symbols; StringIO#seek
			// (strio_seek) does not — a Symbol there raises the Integer TypeError.
			if ioIsStringIO(o) {
				whence = clampInt(vm.toIntCoerce(args[1]))
			} else {
				whence = vm.seekWhence(args[1])
			}
		}
		// io_seek → flush_before_seek → io_unread: the pushback is dropped and
		// SEEK_CUR counts from the logical position (#974).
		o.unreadPushback(true)
		var newPos int
		switch whence {
		case 1: // SEEK_CUR
			newPos = o.pos + amount
		case 2: // SEEK_END
			newPos = len(o.buf) + amount
		case 0: // SEEK_SET
			newPos = amount
		default:
			raise("Errno::EINVAL", "Invalid argument")
		}
		if newPos < 0 {
			raise("Errno::EINVAL", "Invalid argument")
		}
		o.pos, o.fdAt = newPos, newPos
		return object.IntValue(0)
	})
	cls.define("rewind", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioClosedRealIO(o)      // real IO/File raises on a closed stream; StringIO tolerates it
		o.unreadPushback(true) // io_seek(fptr, 0, 0) → io_unread (#974)
		o.pos, o.lineno = 0, 0 // #rewind resets both the position and the line number
		o.fdAt = 0
		return object.IntValue(0)
	})
	cls.define("truncate", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		// rb_io_truncate goes through GetOpenFile then rb_io_check_writable, in
		// that order: a closed stream is "closed stream" whichever mode it had.
		if o.closed && !ioIsStringIO(o) {
			raise("IOError", "closed stream")
		}
		if o.wrClosed { // a read-only stream cannot be truncated
			raise("IOError", "not opened for writing")
		}
		n := clampInt(vm.toIntCoerce(args[0]))
		if n < 0 {
			raise("Errno::EINVAL", "Invalid argument")
		}
		o.unreadPushback(true) // rb_io_check_writable → io_unread (#974)
		o.clipDirty(n)         // io_fflush then ftruncate: nothing pending survives past n
		if n < len(o.buf) {
			o.buf = o.buf[:n]
		} else if n > len(o.buf) {
			o.buf = append(o.buf, make([]byte, n-len(o.buf))...)
		}
		o.syncStr()
		// rb_io_truncate is ftruncate(2) on the descriptor: the file on disk is
		// that size at once, not at the next flush, which is what File.size and a
		// second stream opened on the same path see straight afterwards.
		if o.path != "" && !ioIsStringIO(o) {
			o.truncateOnDisk(int64(n))
		}
		return object.IntValue(0)
	})
	cls.define("read", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckReadable(o)
		o.pipeRefresh()
		lengthGiven := len(args) > 0 && !object.IsNil(args[0])
		// An optional second argument is an output-buffer String (coerced via
		// #to_str): the read fills it (and is returned in its place), and it is
		// cleared when the read yields nil.
		var buf *object.String
		if len(args) > 1 {
			buf = vm.ioBufferArg(args[1])
		}
		result := func(data []byte, isNil bool) object.Value {
			if buf != nil {
				if buf.Frozen {
					raise("FrozenError", "can't modify frozen String: %s", buf.Inspect())
				}
				if isNil {
					buf.SetBytes(nil) // read at EOF clears the buffer, leaving its encoding
					return object.NilV
				}
				if lengthGiven {
					// read(size, buf): the bytes are binary and the buffer's own
					// encoding is left unchanged (io.c io_read: no transcoding path).
					buf.SetBytes(append([]byte(nil), data...))
					return buf
				}
				dec := vm.ioDecodeRead(o, data)
				buf.SetBytes(append([]byte(nil), dec.Bytes()...))
				buf.Enc = dec.Enc // a full read retags the buffer with the read encoding
				return buf
			}
			if isNil {
				return object.NilV
			}
			// read(length) returns a binary (ASCII-8BIT) String; read with no
			// length returns the remainder in the stream's read encoding, transcoded
			// external→internal when an internal encoding is in effect.
			if lengthGiven {
				return object.NewStringBytesEnc(append([]byte(nil), data...), "ASCII-8BIT")
			}
			return vm.ioDecodeRead(o, data)
		}
		if lengthGiven {
			n := clampInt(vm.toIntCoerce(args[0]))
			if n < 0 {
				raise("ArgumentError", "negative length %d given", n)
			}
			if o.pos >= len(o.buf) {
				return result(nil, n > 0) // a length read at EOF is nil; a 0-length read is ""
			}
			wasAt := o.atDescriptor() // io_bufread: an empty rbuf is bypassed
			end := min(o.pos+n, len(o.buf))
			data := o.buf[o.pos:end]
			o.pos = end
			v := result(data, false) // copies data before readThrough compacts buf
			o.readThrough(wasAt)
			return v
		}
		start := min(o.pos, len(o.buf)) // pos= may have moved past the end
		data := o.buf[start:]
		o.pos = len(o.buf)
		v := result(data, false)
		o.readThrough(true) // read_all drains rbuf and reads the rest directly
		return v
	})
	// readpartial(maxlen, out = nil): read up to maxlen bytes, blocking only until
	// some are available. On the in-memory buffer that is the leading maxlen bytes;
	// a zero maxlen yields ""; reading at end of input raises EOFError.
	cls.define("readpartial", func(_ *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckReadable(o)
		o.pipeRefresh()
		n := clampInt(toInt(args[0]))
		if n < 0 {
			raise("ArgumentError", "negative length %d given", n)
		}
		var buf *object.String
		if len(args) > 1 {
			if b, ok := args[1].(*object.String); ok {
				buf = b
			}
		}
		fill := func(data []byte) object.Value {
			if buf != nil {
				if buf.Frozen {
					raise("FrozenError", "can't modify frozen String: %s", buf.Inspect())
				}
				buf.SetBytes(append([]byte(nil), data...))
				return buf
			}
			return object.NewStringBytes(append([]byte(nil), data...))
		}
		if n == 0 {
			return fill(nil)
		}
		if o.pos >= len(o.buf) {
			raise("EOFError", "end of file reached")
		}
		end := min(o.pos+n, len(o.buf))
		data := o.buf[o.pos:end]
		o.pos = end
		return fill(data)
	})
	cls.define("getc", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckReadable(o)
		o.pipeRefresh()
		if o.pos >= len(o.buf) {
			return object.NilV
		}
		r, sz := utf8.DecodeRune(o.buf[o.pos:])
		s := object.NewString(string(r))
		o.pos += sz
		return s
	})
	// setLineGlobals records a successful line read the way MRI's IO#gets family
	// does. $. always becomes the reading IO's line number (a StringIO updates it
	// too). $_ (the "last read line") is set only by the single-line readers —
	// gets/readline (lastLine true) — not by the bulk readlines/each_line, which
	// leave $_ alone, matching MRI. Every caller guards end-of-stream (a nil line)
	// itself, so v is always a real line here.
	setLineGlobals := func(vm *VM, o *IOObj, v object.Value, lastLine bool) {
		vm.globals["$."] = object.IntValue(int64(o.lineno))
		if lastLine {
			vm.globals["$_"] = v
		}
	}
	gets := func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckReadable(o)
		sep, limit, chomp := vm.resolveGetsArgs(args)
		v := vm.ioGetsResolved(o, sep, limit, chomp)
		if v == object.NilV {
			// Reading past the last line clears $_ (but leaves $. reporting the
			// final line number), matching MRI.
			vm.globals["$_"] = object.NilV
		} else {
			setLineGlobals(vm, o, v, true)
		}
		return v
	}
	cls.define("gets", gets)
	cls.define("readline", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		v := gets(vm, self, args, nil)
		if v == object.NilV {
			raise("EOFError", "end of file reached")
		}
		return v
	})
	cls.define("readlines", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		ioCheckReadable(o)
		sep, limit, chomp := vm.resolveGetsArgs(args)
		checkResolvedLimit(limit, "readlines")
		var lines []object.Value
		for {
			v := vm.ioGetsResolved(o, sep, limit, chomp)
			if v == object.NilV {
				break
			}
			setLineGlobals(vm, o, v, false)
			lines = append(lines, v)
		}
		return object.NewArrayFromSlice(lines)
	})
	cls.define("each_line", func(vm *VM, self object.Value, args []object.Value, blk *Proc) object.Value {
		o := self.(*IOObj)
		if blk == nil { // no block ⇒ an Enumerator (buildable even on a closed stream)
			return enumForSized(self, "each_line", enumSizeNil, args...)
		}
		ioCheckReadable(o) // iterating a closed/unreadable stream raises, as in MRI
		sep, limit, chomp := vm.resolveGetsArgs(args)
		checkResolvedLimit(limit, "each_line")
		for {
			v := vm.ioGetsResolved(o, sep, limit, chomp)
			if v == object.NilV {
				break
			}
			setLineGlobals(vm, o, v, false)
			vm.callBlock(blk, []object.Value{v})
		}
		return self
	})
	cls.define("each_char", func(vm *VM, self object.Value, _ []object.Value, blk *Proc) object.Value {
		o := self.(*IOObj)
		if blk == nil { // no block ⇒ an Enumerator (buildable even on a closed stream)
			return enumForSized(self, "each_char", enumSizeNil)
		}
		ioCheckReadable(o) // iterating a closed/unreadable stream raises, as in MRI
		for o.pos < len(o.buf) {
			r, sz := utf8.DecodeRune(o.buf[o.pos:])
			o.pos += sz
			vm.callBlock(blk, []object.Value{object.NewString(string(r))})
		}
		return self
	})
	// #each_codepoint (rb_io_each_codepoint, io.c) yields each character's integer
	// codepoint from the current position; MRI raises ArgumentError on an invalid /
	// incomplete byte sequence and returns an Enumerator (size nil) with no block.
	// It lives here on the shared read protocol so File/IO carry it, not only
	// StringIO.
	cls.define("each_codepoint", func(vm *VM, self object.Value, _ []object.Value, blk *Proc) object.Value {
		o := self.(*IOObj)
		if blk == nil { // no block ⇒ an Enumerator (buildable even on a closed stream)
			return enumForSized(self, "each_codepoint", enumSizeNil)
		}
		ioCheckReadable(o) // iterating an unreadable stream raises, as in MRI
		for o.pos < len(o.buf) {
			r, sz := utf8.DecodeRune(o.buf[o.pos:])
			if r == utf8.RuneError && sz <= 1 { // a lone continuation / invalid byte
				raise("ArgumentError", "invalid byte sequence in UTF-8")
			}
			o.pos += sz
			vm.callBlock(blk, []object.Value{object.IntValue(int64(r))})
		}
		return self
	})
	// #each is a true alias of #each_line — it must share the method entry so
	// IO.instance_method(:each) == IO.instance_method(:each_line), as in MRI.
	defineBuiltinSecondName(cls, "each", "each_line")
}

// seekWhence resolves a seek / sysseek whence argument to a SEEK_* constant,
// mirroring MRI's interpret_seek_whence (io.c): the symbols :SET/:CUR/:END and
// :DATA/:HOLE map to their constants, and anything else is coerced through
// #to_int (a Symbol that is not one of those raises the Integer TypeError).
func (vm *VM) seekWhence(v object.Value) int {
	if s, ok := v.(object.Symbol); ok {
		switch string(s) {
		case "SET":
			return 0
		case "CUR":
			return 1
		case "END":
			return 2
		case "DATA":
			return 3
		case "HOLE":
			return 4
		}
		raise("TypeError", "no implicit conversion of Symbol into Integer")
	}
	return clampInt(vm.toIntCoerce(v))
}

// ioIsStringIO reports whether o is a StringIO (or a subclass), which — unlike a
// real IO/File — tolerates #pos / #pos= on a closed stream rather than raising.
func ioIsStringIO(o *IOObj) bool {
	for c := o.cls; c != nil; c = c.super {
		if c.name == "StringIO" {
			return true
		}
	}
	return false
}

// defStringIOExtra installs the StringIO-only surface that MRI adds on top of the
// shared read/write protocol: the allocate/new/open class methods, the private
// #initialize and #reopen instance methods (which share the backing-string setup
// in stringIOSetup), #string=, and the StringIO-specific overrides of
// #sync/#binmode/#close_read/#close_write/#fcntl whose behaviour differs from a
// real IO's.
// includeStringIOEnumerable mixes Enumerable into IO and StringIO (whose #each
// yields lines), as in MRI. It runs after the prelude, where Enumerable is
// defined.
func (vm *VM) includeStringIOEnumerable() {
	if en, ok := vm.consts["Enumerable"].(*RClass); ok {
		for _, name := range []string{"IO", "StringIO"} {
			if c, ok := vm.consts[name].(*RClass); ok {
				c.includes = append(c.includes, en)
			}
		}
	}
}

func defStringIOExtra(vm *VM, cls *RClass) {
	// StringIO::VERSION — the bundled stringio gem version (specs guard behaviour on
	// it via version_is / guard blocks). Matches MRI 4.0.6's stringio 3.2.0.
	cls.consts["VERSION"] = object.NewFrozenStringView("3.2.0")
	// StringIO.allocate returns a bare, uninitialised StringIO (an IOObj rather
	// than the generic RObject) so a following #initialize / #reopen can populate
	// it — the StringIO.allocate; io.send(:initialize, ...) construction MRI allows.
	cls.smethods["allocate"] = &Method{name: "allocate", owner: cls, native: func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		return &IOObj{cls: self.(*RClass), isStr: true}
	}}
	cls.smethods["new"] = &Method{name: "new", owner: cls, native: func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := &IOObj{cls: self.(*RClass), isStr: true}
		stringIOSetup(vm, o, args)
		return o
	}}
	// StringIO.open(...) { |io| ... } opens like .new and, when a block is given,
	// yields self, then closes it AND drops its backing string (#string ⇒ nil)
	// afterwards — even if the block raises — returning the block's value. Without
	// a block it behaves exactly like .new.
	cls.smethods["open"] = &Method{name: "open", owner: cls, native: func(vm *VM, self object.Value, args []object.Value, blk *Proc) object.Value {
		o := &IOObj{cls: self.(*RClass), isStr: true}
		stringIOSetup(vm, o, args)
		if blk == nil {
			return o
		}
		defer func() { o.closed, o.strNil, o.strObj = true, true, nil }()
		return vm.callBlock(blk, []object.Value{o})
	}}
	cls.define("initialize", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		stringIOSetup(vm, self.(*IOObj), args)
		return self
	})
	vm.setInstanceVisibility(cls, "initialize", visPrivate) // MRI keeps #initialize private
	cls.define("reopen", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		// A single non-String argument is (converted to) a StringIO whose backing
		// string and mode self adopts — MRI tries #to_strio here, never #to_str.
		if len(args) == 1 && !object.IsNil(args[0]) {
			if _, isStr := args[0].(*object.String); !isStr {
				src, ok := stringIOToStrIO(vm, args[0])
				if !ok {
					raise("TypeError", "no implicit conversion of %s into StringIO", classNameOf(args[0]))
				}
				o.buf, o.strObj, o.strNil = src.buf, src.strObj, false
				o.pos, o.lineno, o.appendMode = 0, 0, src.appendMode
				o.rdClosed, o.wrClosed, o.closed = src.rdClosed, src.wrClosed, false
				o.rdModeOff, o.wrModeOff = src.rdModeOff, src.wrModeOff
				return o
			}
		}
		stringIOSetup(vm, o, args)
		return o
	})
	// #string= replaces the backing string (coercing via #to_str), resetting the
	// position and line number, and returns the assigned string.
	cls.define("string=", func(vm *VM, self object.Value, args []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		s := stringIOStrArg(vm, args[0])
		o.strObj, o.buf, o.strNil = s, s.MutableBytes(), false
		o.pos, o.lineno = 0, 0
		return s
	})
	// StringIO#sync is always true and cannot be turned off, unlike a real IO's.
	cls.define("sync", func(_ *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		return object.Bool(true)
	})
	cls.define("sync=", func(_ *VM, _ object.Value, args []object.Value, _ *Proc) object.Value {
		return args[0]
	})
	// StringIO#binmode sets the external encoding to ASCII-8BIT (BINARY), clears
	// any internal encoding, and returns self.
	cls.define("binmode", func(_ *VM, self object.Value, _ []object.Value, _ *Proc) object.Value {
		o := self.(*IOObj)
		o.binmode = true
		o.extEnc, o.intEnc = "ASCII-8BIT", ""
		return self
	})
	// StringIO#close_read / #close_write (the mode-off IOError guard) live in the
	// shared defIOReadExtra, keyed on rdModeOff/wrModeOff which only StringIO sets.
	// StringIO#fcntl is unsupported, as in MRI.
	cls.define("fcntl", func(_ *VM, _ object.Value, _ []object.Value, _ *Proc) object.Value {
		raise("NotImplementedError", "fcntl() function is unimplemented on this machine")
		return object.NilV
	})
}

// stringIOSetup populates (or resets, for #reopen / #initialize on an existing
// object) a StringIO IOObj from its (string, mode, options) arguments, matching
// MRI's StringIO#initialize: the passed String becomes the live backing object,
// the mode (a String, an Integer flag set, or a :mode option) fixes the read /
// write / append / truncate capabilities, and a frozen backing string raises
// Errno::EACCES for a writable mode or FrozenError for a truncating one.
func stringIOSetup(vm *VM, o *IOObj, args []object.Value) {
	o.isStr = true
	o.pos, o.lineno = 0, 0
	o.closed, o.strNil, o.appendMode = false, false, false
	o.extEnc, o.intEnc = "", ""

	var modeVal object.Value // Integer flag set or String access mode, once resolved
	binGiven, binVal, textGiven, encGiven := false, false, false, false
	if h, ok := lastHash(args); ok {
		args = args[:len(args)-1]
		if v, ok := h.Get(object.Symbol("mode")); ok && !object.IsNil(v) {
			modeVal = stringIOModeVal(vm, v)
		}
		if v, ok := h.Get(object.Symbol("binmode")); ok {
			binGiven, binVal = true, v.Truthy()
		}
		if _, ok := h.Get(object.Symbol("textmode")); ok {
			textGiven = true
		}
		for _, k := range []string{"encoding", "external_encoding", "internal_encoding"} {
			if _, ok := h.Get(object.Symbol(k)); ok {
				encGiven = true
			}
		}
	}
	// A second positional argument is the mode, overriding a :mode option.
	if len(args) > 1 && !object.IsNil(args[1]) {
		modeVal = stringIOModeVal(vm, args[1])
	}
	// The ":"/"b"/"t" flags only exist on a String mode; an Integer flag set never
	// carries them, so these checks and the binary detection apply to a String mode.
	modeStr, _ := modeVal.(*object.String)
	modeBase := ""
	if modeStr != nil {
		modeBase = modeStr.Str()
		if i := strings.IndexByte(modeBase, ':'); i >= 0 {
			modeBase = modeBase[:i]
		}
	}
	modeHasBT := strings.ContainsAny(modeBase, "bt")
	// Reject the ways MRI forbids specifying an encoding or the binary/text choice
	// twice: an encoding both in the mode string and as an option; binmode /
	// textmode both as a b/t mode flag and as an option, or as two options at once.
	if encGiven && modeStr != nil && strings.Contains(modeStr.Str(), ":") {
		raise("ArgumentError", "encoding specified twice")
	}
	if (binGiven || textGiven) && modeHasBT {
		raise("ArgumentError", "mode specified twice")
	}
	if binGiven && textGiven {
		raise("ArgumentError", "both textmode and binmode specified")
	}

	var s *object.String
	if len(args) > 0 && !object.IsNil(args[0]) {
		s = stringIOStrArg(vm, args[0])
	}
	read, write, trunc, appnd := true, true, false, false
	switch {
	case modeVal == nil:
		// With no explicit mode, a frozen backing string opens read-only; a mutable
		// one (or none) is read/write, matching MRI.
		if s != nil && s.Frozen {
			write = false
		}
	case modeStr != nil:
		read, write, trunc, appnd = stringIOModeFlags(modeStr.Str())
	default: // Integer flag set (IO::RDONLY | IO::TRUNC | ...)
		read, write, trunc, appnd = stringIOFlagBits(int64(modeVal.(object.Integer)))
	}
	if s != nil && s.Frozen {
		if write {
			raise("Errno::EACCES", "Permission denied")
		}
		if trunc {
			raise("FrozenError", "can't modify frozen String: %s", s.Inspect())
		}
	}
	if s == nil {
		s = object.NewString("")
	} else if trunc {
		s.SetBytes(nil) // truncate the backing string in place, keeping its identity/encoding
	}
	o.strObj = s
	o.buf = s.MutableBytes()
	if strings.Contains(modeBase, "b") || (binGiven && binVal) {
		o.extEnc = "ASCII-8BIT"
	}
	o.rdClosed, o.wrClosed = !read, !write
	o.rdModeOff, o.wrModeOff = !read, !write
	o.appendMode = appnd
}

// stringIOStrArg coerces a StringIO backing-string argument to a String object,
// returning the very object passed (so #string preserves identity) or the result
// of #to_str, and raising TypeError when neither applies.
func stringIOStrArg(vm *VM, v object.Value) *object.String {
	if s, ok := v.(*object.String); ok {
		return s
	}
	if vm.respondsToDynamic(v, "to_str") {
		if s, ok := vm.send(v, "to_str", nil, nil).(*object.String); ok {
			return s
		}
	}
	raise("TypeError", "no implicit conversion of %s into String", classNameOf(v))
	return nil
}

// stringIOToStrIO resolves a #reopen source that must be a StringIO: the object
// itself when it is one, or the result of #to_strio. It never falls back to
// #to_str — MRI's single-argument #reopen does not try a String conversion.
func stringIOToStrIO(vm *VM, v object.Value) (*IOObj, bool) {
	if o, ok := v.(*IOObj); ok && o.isStr {
		return o, true
	}
	if vm.respondsToDynamic(v, "to_strio") {
		if o, ok := vm.send(v, "to_strio", nil, nil).(*IOObj); ok {
			return o, true
		}
	}
	return nil, false
}

// ioGets reads one line from o using MRI's (sep, limit, chomp:) argument shapes,
// returning nil at end of input and advancing #lineno on a successful read. It is
// the single-shot entry used by ARGF#gets and the IRB reader; the coercion and
// $/ default live in resolveGetsArgs, shared with the StringIO/IO gets family.
func (vm *VM) ioGets(o *IOObj, args []object.Value) object.Value {
	sep, limit, chomp := vm.resolveGetsArgs(args)
	return vm.ioGetsResolved(o, sep, limit, chomp)
}

// enumSizeNil is the #size block for a reader Enumerator (each_line/each_char/
// each_byte with no block): the number of elements a buffered read will yield is
// not known in advance, so #size is nil, matching MRI.
func enumSizeNil(*VM) object.Value { return object.NilV }

// ioGetsResolved reads one line from o with already-resolved (sep, limit, chomp)
// — the coercion of the separator/limit arguments has been done once by the
// caller so a bulk reader (readlines/each_line) never re-runs a #to_str/#to_int
// side effect per line. A successful (non-nil) read advances #lineno.
func (vm *VM) ioGetsResolved(o *IOObj, sep getsSep, limit int, chomp bool) object.Value {
	o.pipeRefresh()
	v := vm.ioGetsLine(o, sep, limit, chomp)
	if v != object.NilV {
		o.lineno++
		// A line is read in the external encoding (the separator is matched on those
		// bytes) then transcoded to the internal encoding and tagged, exactly like a
		// whole-stream read (io.c rb_io_getline_1 → io_enc_str).
		if s, ok := v.(*object.String); ok {
			v = vm.ioDecodeRead(o, s.Bytes())
		}
	}
	return v
}

// resolveGetsArgs decodes the (sep, limit, chomp:) arguments of the StringIO/IO
// gets family, coercing a non-String separator via #to_str and a non-Integer
// limit via #to_int exactly once, and defaulting the separator to $/ (the input
// record separator) when none is given. A nil separator selects whole-remainder
// mode; an Integer first positional is the byte limit.
func (vm *VM) resolveGetsArgs(args []object.Value) (sep getsSep, limit int, chomp bool) {
	sep, limit = vm.defaultGetsSep(), -1
	if h, ok := lastHash(args); ok {
		if v, ok := h.Get(object.Symbol("chomp")); ok {
			chomp = v.Truthy()
		}
		args = args[:len(args)-1]
	}
	// gets/readline/each_line take at most a separator and a limit (chomp: is a
	// keyword, stripped above); more positional arguments raise ArgumentError.
	if len(args) > 2 {
		raise("ArgumentError", "wrong number of arguments (given %d, expected 0..2)", len(args))
	}
	if len(args) > 0 {
		switch a := args[0].(type) {
		case object.Integer:
			limit = clampInt(a)
		case *object.String:
			sep = getsSep{s: a.Str(), set: true}
		default:
			switch {
			case object.IsNil(args[0]):
				sep = getsSep{s: "", set: true, nilSep: true}
			case vm.respondsToDynamic(args[0], "to_str"):
				// A #to_str-convertible first argument is the separator (MRI checks
				// the String conversion before the Integer one).
				sep = getsSep{s: string(vm.strArgConv(args, 0)), set: true}
			default:
				// Otherwise a single non-String positional is the byte limit,
				// coerced via #to_int (gets(obj) where obj defines only #to_int).
				// The limit is a C off_t, so a Bignum too large raises RangeError
				// rather than TypeError (io.c rb_io_getline_1 / NUM2OFFT).
				limit = vm.ioOfftArg(args[0])
			}
		}
	}
	if len(args) > 1 && !object.IsNil(args[1]) {
		limit = vm.ioOfftArg(args[1])
	}
	return sep, limit, chomp
}

// optChomp returns whether chomp is in effect given a separated options Hash
// (IO.readlines/foreach carry their keyword arguments there rather than as a
// trailing positional Hash): a chomp: entry in opts overrides the incoming value.
func optChomp(opts *object.Hash, cur bool) bool {
	if opts != nil {
		if v, ok := opts.Get(object.Symbol("chomp")); ok {
			return v.Truthy()
		}
	}
	return cur
}

// defaultGetsSep returns the separator used when gets is called with no explicit
// one: the input record separator $/ when it holds a String, else "\n".
func (vm *VM) defaultGetsSep() getsSep {
	if s, ok := vm.gvar("$/").(*object.String); ok {
		return getsSep{s: s.Str(), set: true}
	}
	// $/ is a String or nil and nothing else (deprecated_str_setter refuses the
	// rest), so the only way here is a nil $/. io.c v3_4_0 rb_io_getline_1 takes
	// `rs = rb_rs` when no separator is passed, and a NIL rs leaves rsptr/rslen at
	// zero so appendline never stops — the whole remainder comes back as one
	// line, exactly as an explicit gets(nil) does. Falling back to "\n" here read
	// one line instead.
	return getsSep{s: "", set: true, nilSep: true}
}

// checkResolvedLimit raises ArgumentError for an explicit limit of 0 on a
// line-iterating read (readlines/each_line), matching MRI (a 0-byte line would
// never advance the cursor).
func checkResolvedLimit(limit int, meth string) {
	if limit == 0 {
		raise("ArgumentError", "invalid limit: 0 for %s", meth)
	}
}

// getsSep is a resolved line separator for ioGetsLine.
type getsSep struct {
	s      string
	set    bool // an explicit separator was given (else the "\n" default)
	nilSep bool // an explicit nil separator: read the whole remainder as one line
}

// ioGetsLine reads one line honouring the separator, an optional byte limit
// (negative for none) and chomp, advancing the cursor. It returns nil at EOF.
func (vm *VM) ioGetsLine(o *IOObj, sep getsSep, limit int, chomp bool) object.Value {
	if o.pos >= len(o.buf) {
		return object.NilV
	}
	if sep.set && sep.s == "" && !sep.nilSep { // an empty separator selects paragraph mode
		return ioGetsParagraph(o, limit, chomp)
	}
	rest := o.buf[o.pos:]
	end := len(o.buf) // default: read to end (nil separator, or separator not found)
	if !sep.nilSep {
		if i := strings.Index(string(rest), sep.s); i >= 0 {
			end = o.pos + i + len(sep.s)
		}
	}
	if limit >= 0 && o.pos+limit < end {
		ext, _ := vm.ioReadEnc(o)
		end = vm.relaxGetsLimit(o.buf, o.pos, o.pos+limit, end, ext)
	}
	line := o.buf[o.pos:end]
	o.pos = end
	if chomp && !sep.nilSep {
		line = getsChomp(line, sep.s)
	}
	return object.NewString(string(line))
}

// relaxGetsLimit returns the end offset a byte-limited gets should actually stop
// at. io.c rb_io_getline_0 does not cut a line in the middle of a character: when
// the limit is exhausted and the trailing character is still incomplete
// (MBCLEN_NEEDMORE_P on the last character), it relaxes the limit by one byte and
// reads again, up to an extra_limit of 16 bytes. The trailing character is
// re-anchored on every pass (rb_enc_prev_char), which is what makes a run of
// truncated leads consume the full 16 rather than stopping at the first invalid
// sequence. hardEnd caps the relaxation at the separator (or end of stream), as
// appendline's newline check does.
func (vm *VM) relaxGetsLimit(buf []byte, start, end, hardEnd int, enc string) int {
	switch enc {
	case "", "ASCII-8BIT", "US-ASCII", "ISO-8859-1":
		return end // a single-byte encoding has no character to split
	}
	anchor := start
	for extra := 16; extra > 0 && end < hardEnd && anchor < end; extra-- {
		anchor += lastCharStart(vm, buf[anchor:end], enc)
		if _, _, _, st := vm.decodeCharFrom(buf[anchor:end], enc); st != stepIncomplete {
			return end
		}
		end++
	}
	return end
}

// lastCharStart returns the offset within s at which its final character begins,
// walking the characters forward from the start of the slice (MRI's
// rb_enc_prev_char scans backwards from the end, but only ever to find the same
// boundary). An invalid sequence is stepped over by its maximal valid subpart, so
// a run of truncated leads re-anchors on the last of them.
func lastCharStart(vm *VM, s []byte, enc string) int {
	last := 0
	for i := 0; i < len(s); {
		last = i
		_, n, _, st := vm.decodeCharFrom(s[i:], enc)
		if st == stepIncomplete {
			return last
		}
		// Every codec consumes at least one byte once it has decided (an invalid
		// lead reports a one-byte subpart), so the floor is a guard, not a branch.
		i += max(n, 1)
	}
	return last
}

// getsChomp removes a single trailing separator run from line (the "\n" default
// also strips a preceding "\r", matching MRI's universal-newline chomp).
func getsChomp(line []byte, sep string) []byte {
	if sep == "\n" {
		if n := len(line); n > 0 && line[n-1] == '\n' {
			line = line[:n-1]
			if n := len(line); n > 0 && line[n-1] == '\r' {
				line = line[:n-1]
			}
		}
		return line
	}
	return []byte(strings.TrimSuffix(string(line), sep))
}

// ioGetsParagraph implements gets/each_line paragraph mode (an empty separator):
// leading blank lines are skipped, then the paragraph up to the run of two or
// more newlines that terminates it (or end of input) is returned. A non-negative
// limit caps the number of bytes returned. A StringIO keeps the whole terminating
// newline run in the result, whereas a real IO/File keeps only the two newlines
// that close the paragraph — matching MRI, whose StringIO and IO differ here.
//
// io.c v3_4_0 rb_io_getline_1 brackets a paragraph read with TWO swallow(fptr,
// '\n') calls: one before the read ("rspara = 1; swallow(fptr, '\n');") and one
// after it ("if (rspara && c != EOF) swallow(fptr, '\n');"). The trailing one is
// the reason the STREAM advances past the whole newline run even though the
// returned string keeps only the two separator newlines — and it runs whether or
// not the read was cut short by a limit, so gets("", 3) on "a\nb\n\n\n\nc" leaves
// the stream at "c". Only the post-read swallow is conditional on the stream not
// being a StringIO: stringio.c has no equivalent, so a StringIO leaves the extra
// newlines in place for the next read.
func ioGetsParagraph(o *IOObj, limit int, chomp bool) object.Value {
	for o.pos < len(o.buf) && o.buf[o.pos] == '\n' { // swallow(fptr, '\n') before the read
		o.pos++
	}
	if o.pos >= len(o.buf) {
		return object.NilV
	}
	stringIO := o.cls != nil && o.cls.name == "StringIO"
	start := o.pos
	end := len(o.buf)
	sepFound := false
	if idx := strings.Index(string(o.buf[start:]), "\n\n"); idx >= 0 {
		sepFound = true
		end = start + idx
		for end < len(o.buf) && o.buf[end] == '\n' { // consume the whole newline run
			end++
		}
		if !stringIO { // real IO keeps only two
			if two := start + idx + 2; two < end {
				end = two
			}
		}
	}
	if limit >= 0 && start+limit < end {
		end = start + limit
	}
	o.pos = end
	if !stringIO { // swallow(fptr, '\n') after the read
		for o.pos < len(o.buf) && o.buf[o.pos] == '\n' {
			o.pos++
		}
	}
	line := o.buf[start:end]
	if chomp && sepFound { // chomp strips the terminating newline run (the paragraph
		for len(line) > 0 && line[len(line)-1] == '\n' { // separator), not a lone EOF "\n"
			line = line[:len(line)-1]
		}
	}
	return object.NewString(string(line))
}

// ioPuts writes args to self with Kernel#puts semantics (arrays flattened, a
// trailing newline added unless already present; no args ⇒ a lone newline).
// Every piece is emitted through ioWritev — self's #write, dispatched — rather
// than the buffer directly, so a stream that overrides #write sees puts's
// output, as in MRI; each value is also stringified through its (possibly
// user-defined) #to_s.
//
// The line and its terminator go to ioWritev as TWO pieces, because rb_io_puts
// (io.c:8959) builds `args[]` that way and hands both to rb_io_writev in one
// call. A stream that records its arguments sees write("hi", "\n"), not
// write("hi\n").
func (vm *VM) ioPuts(self object.Value, args []object.Value) {
	write := func(ss ...string) { vm.ioWritev(self, ss...) }
	if len(args) == 0 {
		write("\n")
		return
	}
	for _, a := range args {
		vm.ioPutsValueRec(write, a, nil)
	}
}

// ioPutsValueRec emits one puts value through write, guarding against a
// self-referential array: puts recurses into nested arrays (each element on its
// own line), so a member that is its own container is written as "[...]" (as MRI
// does) rather than looping forever. seen tracks the arrays currently expanding.
func (vm *VM) ioPutsValueRec(write func(...string), v object.Value, seen map[*object.Array]struct{}) {
	if arr, ok := v.(*object.Array); ok {
		if _, rec := seen[arr]; rec {
			write("[...]", "\n")
			return
		}
		if seen == nil {
			seen = map[*object.Array]struct{}{}
		}
		seen[arr] = struct{}{}
		defer delete(seen, arr)
		// An empty array writes nothing (MRI), unlike a no-arg puts which writes a
		// lone newline.
		for _, e := range arr.Elems {
			vm.ioPutsValueRec(write, e, seen)
		}
		return
	}
	// A non-Array object that implements #to_ary is expanded like an Array (each
	// element on its own line), matching MRI's puts — which tries #to_ary before
	// falling back to #to_s.
	if vm.respondsToDynamic(v, "to_ary") {
		if arr, ok := vm.send(v, "to_ary", nil, nil).(*object.Array); ok {
			vm.ioPutsValueRec(write, arr, seen)
			return
		}
	}
	// rb_io_puts (io.c:8979-8990) appends rb_default_rs as a SECOND piece rather
	// than concatenating it, and builds three shapes, all of which this mirrors:
	// an EMPTY line writes the separator alone (`args[n++] = rb_default_rs`, n=1);
	// a line already ending in a newline writes itself alone (n=1); anything else
	// writes line and separator as two pieces (n=2).
	s := vm.displayStr(v)
	switch {
	case s == "":
		write("\n")
	case strings.HasSuffix(s, "\n"):
		write(s)
	default:
		write(s, "\n")
	}
}

// optStrGlobal reads a global that is meaningful only when set to a String — the
// output field/record separators $, and $\ that #print honours. It reports the
// separator and whether one is in effect (a nil or unset global ⇒ false).
func (vm *VM) optStrGlobal(name string) (string, bool) {
	if s, ok := vm.gvar(name).(*object.String); ok {
		return s.Str(), true
	}
	return "", false
}

// ioBufferArg resolves the output-buffer argument of #read/#readpartial to a
// mutable String, coercing a non-String via #to_str (as MRI does). Anything that
// is neither a String nor #to_str-convertible raises TypeError.
func (vm *VM) ioBufferArg(v object.Value) *object.String {
	if s, ok := v.(*object.String); ok {
		return s
	}
	if vm.respondsToDynamic(v, "to_str") {
		if s, ok := vm.send(v, "to_str", nil, nil).(*object.String); ok {
			return s
		}
	}
	raise("TypeError", "no implicit conversion of %s into String", classNameOf(v))
	return nil
}

// displayStr is MRI's rb_obj_as_string: the string an object DISPLAYS as, which
// is what #puts, #print, #write and $stdout's siblings each write.
//
//	if (RB_TYPE_P(obj, T_STRING)) return obj;
//	str = rb_funcall(obj, idTo_s, 0);
//	return rb_obj_as_string_result(str, obj);   /* rb_any_to_s if not a String */
//
// A String is returned AS IS -- MRI never re-dispatches #to_s on one, so a
// redefined String#to_s does not change what `puts "s"` prints (measured).
// Everything else dispatches #to_s, and a #to_s that answers with a non-String
// falls back to the object's own rendering.
//
// The dispatch used to be reserved for *RObject -- a user object -- while every
// built-in value type took its Go-level ToS() directly. That was a fast path
// with no guard, and it was observable on seven of nine core classes at once:
//
//	class Integer; def to_s; "HIJACKED"; end; end
//	puts 1       ruby 4.0.5  HIJACKED    before  1
//	print 1      ruby 4.0.5  HIJACKED    before  1
//	"#{1}"       ruby 4.0.5  HIJACKED            HIJACKED   (interpolation was right)
//
// so the same object rendered two ways in one program depending on which route
// reached it. Symbol, Float, Hash, NilClass, TrueClass, Range and Array behaved
// the same way.
//
// The remaining gap is the fallback's shape: MRI's rb_any_to_s carries the
// object's address and rbgo's ToS() does not (`#<Weird>` where ruby gives
// `#<Weird:0x…>`). That is #756, and it is not this function's doing.
func (vm *VM) displayStr(v object.Value) string {
	// RB_TYPE_P(v, T_STRING) includes a SUBCLASS instance, which in rbgo is an
	// *RObject carrying the String in its builtin slot -- so a bare type
	// assertion misses it, and the dispatch below would then answer a redefined
	// #to_s where MRI answers the string itself:
	//
	//	class S < String; def to_s; "SUB"; end; end
	//	puts S.new("x")      ruby 4.0.5  x      a bare assertion  SUB
	//	S.new("x").to_s      ruby 4.0.5  SUB    -- still SUB, both ways
	//
	// (The interpolation route needs the same arm and gets it as stringTypeOf in
	// the OpObjToString opcode; whichever of the two lands second should use the
	// one helper rather than keep both.)
	if s, ok := v.(*object.String); ok {
		return s.Str()
	}
	if o, ok := v.(*RObject); ok {
		if s, ok := o.builtin.(*object.String); ok {
			return s.Str()
		}
	}
	if r, ok := vm.send(v, "to_s", nil, nil).(*object.String); ok {
		return r.Str()
	}
	return v.ToS()
}

// inspectStr renders v the way Kernel#p does: a user object goes through its
// (possibly user-defined) #inspect; built-in value types use their native
// Inspect. A non-String #inspect result falls back to the native Inspect.
func (vm *VM) inspectStr(v object.Value) string {
	switch v.(type) {
	case *RObject:
	case *Set:
		// A Set dispatches too: its members are inspected through Ruby (a member's
		// own #inspect counts, as rb_inspect calls it), an anonymous subclass is
		// named by its #<Class:0x…> identity, and a subclass may override #inspect.
	default:
		return v.Inspect()
	}
	r := vm.send(v, "inspect", nil, nil)
	if s, ok := r.(*object.String); ok {
		return s.Str()
	}
	return v.Inspect()
}

// ioCheckOpen raises IOError when writing to a closed stream (fully closed, or
// with its write half shut by #close_write).
func ioCheckOpen(o *IOObj) {
	if o.closed {
		raise("IOError", "closed stream")
	}
	if o.wrClosed {
		raise("IOError", "not opened for writing")
	}
}

// ioCheckReadable raises IOError when reading from a stream whose read half is
// unavailable: a fully closed stream ("closed stream") or one shut for reading by
// #close_read ("not opened for reading").
func ioCheckReadable(o *IOObj) {
	if o.closed {
		raise("IOError", "closed stream")
	}
	if o.rdClosed {
		raise("IOError", "not opened for reading")
	}
}

// ioClosedRealIO raises IOError "closed stream" when a real IO/File is closed. It
// is a no-op for a StringIO, whose #flush/#fsync/#tty?/#sync tolerate a closed
// stream where a real IO raises (MRI).
func ioClosedRealIO(o *IOObj) {
	if o.closed && !ioIsStringIO(o) {
		raise("IOError", "closed stream")
	}
}

// ioOfftArg coerces a stream position/offset argument the way MRI's NUM2OFFT
// does: an Integer or #to_int value narrowed to the off_t (a long long) the
// position is stored in, raising RangeError for a Bignum too large to fit.
func (vm *VM) ioOfftArg(v object.Value) int {
	return clampInt(vm.ioOfftArg64(v))
}

// ioOfftArg64 is ioOfftArg without the narrowing to int: an off_t is 64 bits on
// every platform MRI builds for, and a file offset passed to the OS must not be
// clamped to 2**31-1 on a 32-bit target (#973).
func (vm *VM) ioOfftArg64(v object.Value) int64 {
	if _, ok := v.(*object.Bignum); ok {
		raise("RangeError", "bignum too big to convert into 'long long'")
	}
	return int64(vm.toIntCoerce(v))
}

// ioCIntArg coerces an argument the way MRI's NUM2INT does for a value stored in
// a C int (e.g. #lineno=): an Integer or #to_int value that fits a 32-bit int,
// raising RangeError for a Bignum or for an in-range-Integer that still overflows
// the int.
func (vm *VM) ioCIntArg(v object.Value) int {
	if _, ok := v.(*object.Bignum); ok {
		raise("RangeError", "bignum too big to convert into 'long'")
	}
	n := vm.toIntCoerce(v)
	if n < -2147483648 || n > 2147483647 { // int32 bounds
		raise("RangeError", "integer %d too big to convert to 'int'", n)
	}
	return clampInt(n)
}

// toInt coerces a small Integer position/length argument to int64 (raising for
// anything else, including a Bignum — a stream offset that large is nonsensical).
func toInt(v object.Value) int64 {
	if n, ok := v.(object.Integer); ok {
		return int64(n)
	}
	raise("TypeError", "no implicit conversion of %s into Integer", classNameOf(v))
	return 0
}
