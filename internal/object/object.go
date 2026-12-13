// Package object holds the runtime value representation.
//
// Phase 0 keeps Value minimal: a small interface plus concrete value types.
// Per plan-rbgo.md §4 (and the critique folded into it), the eventual design
// must add RClass(*VM) for dynamic dispatch and split Fixnum/Bignum so the
// common integer does not carry a nil *big.Int word. None of that exists yet —
// this is the deliberately-thin vertical slice.
package object

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

// reprSeen tracks the container values currently being rendered by repr, so a
// self-referential Array/Hash prints "[...]"/"{...}" (as MRI does) instead of
// recursing until the Go stack overflows. The VM serialises inspect under its
// GVL, but the map is still mutex-guarded so it is data-race-free under -race;
// the lock is held only for the set operations, never across the recursion.
var (
	reprMu   sync.Mutex
	reprSeen = map[Value]struct{}{}
)

// ReprEnter marks v as in-progress and reports whether rendering may proceed;
// false means v is already being rendered (a cycle). Every true return must be
// paired with a ReprLeave(v).
func ReprEnter(v Value) bool {
	reprMu.Lock()
	defer reprMu.Unlock()
	if _, ok := reprSeen[v]; ok {
		return false
	}
	reprSeen[v] = struct{}{}
	return true
}

// ReprLeave clears the in-progress mark set by a successful ReprEnter(v).
func ReprLeave(v Value) {
	reprMu.Lock()
	delete(reprSeen, v)
	reprMu.Unlock()
}

// Value is the interface implemented by every Ruby value.
//
// ToS  backs to_s / puts / string interpolation.
// Inspect backs inspect / p.
// Truthy implements Ruby truthiness: everything is truthy except false and nil.
type Value interface {
	ToS() string
	Inspect() string
	Truthy() bool
}

// Integer is a 64-bit integer (the common case). Arithmetic that overflows
// int64 promotes to a Bignum; both report their class as Integer, so the
// Fixnum/Bignum split is transparent (as in Ruby 4.0).
type Integer int64

func (i Integer) ToS() string     { return strconv.FormatInt(int64(i), 10) }
func (i Integer) Inspect() string { return i.ToS() }
func (i Integer) Truthy() bool    { return true }

// Bignum is an arbitrary-precision integer (the int64 overflow case). It is held
// immutably: results are always fresh big.Ints, never mutated in place.
type Bignum struct{ I *big.Int }

func (b *Bignum) ToS() string     { return b.I.String() }
func (b *Bignum) Inspect() string { return b.I.String() }
func (b *Bignum) Truthy() bool    { return true }

// NormInt returns an Integer when z fits in int64, else a Bignum — so a result
// that shrinks back into range demotes automatically.
func NormInt(z *big.Int) Value {
	if z.IsInt64() {
		return IntValue(z.Int64())
	}
	return &Bignum{I: z}
}

// BigOf returns the big.Int value of an Integer or Bignum (ok=false otherwise).
func BigOf(v Value) (*big.Int, bool) {
	switch x := v.(type) {
	case Integer:
		return big.NewInt(int64(x)), true
	case *Bignum:
		return x.I, true
	}
	return nil, false
}

// Float is a 64-bit float.
type Float float64

func (f Float) ToS() string {
	v := float64(f)
	if math.IsInf(v, 1) {
		return "Infinity"
	}
	if math.IsInf(v, -1) {
		return "-Infinity"
	}
	if math.IsNaN(v) {
		return "NaN"
	}
	// MRI's flo_to_s (numeric.c) lays the shortest round-tripping digits out in
	// fixed notation when the decimal point falls within -3..DBL_DIG (15), and in
	// exponential notation otherwise. Go's 'g' verb decides differently — it
	// compares the exponent against the number of significant digits — so 1e6
	// rendered as "1e+06" where Ruby prints "1000000.0", and 1e15 as
	// "1e+15" where Ruby prints "1.0e+15".
	//
	// 'e' with precision -1 gives the shortest digits plus the exponent, which is
	// what decides the layout. Atoi cannot fail on an exponent Go just produced.
	e := strconv.FormatFloat(v, 'e', -1, 64)
	at := strings.IndexByte(e, 'e')
	exp, _ := strconv.Atoi(e[at+1:])
	if decpt := exp + 1; decpt < -3 || decpt > 15 {
		// Ruby always shows a fractional digit in the mantissa: 1.0e-06, not 1e-06.
		mant := e[:at]
		if !strings.ContainsRune(mant, '.') {
			mant += ".0"
		}
		return mant + e[at:]
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	// And a decimal point in fixed notation: 1.0, not 1.
	if !strings.ContainsRune(s, '.') {
		s += ".0"
	}
	return s
}
func (f Float) Inspect() string { return f.ToS() }
func (f Float) Truthy() bool    { return true }

// Complex is a Ruby Complex number. Its real and imaginary parts are themselves
// numeric Values (Integer/Bignum/Float), so Complex(1, 2) keeps Integer parts
// and renders "(1+2i)" while Complex(1.5, 2) renders "(1.5+2i)", matching MRI.
// A part may also be a Rational (e.g. the `2.5ri` literal yields
// Complex(0, Rational(5,2)), inspected as "(0+(5/2)*i)").
type Complex struct{ Re, Im Value }

func (c *Complex) ToS() string { return c.Re.ToS() + imagPart(c.Im) }

// Inspect renders the parenthesised form, e.g. "(1+2i)". A Rational component
// is shown in its own parenthesised inspect form and a Rational imaginary part
// is written as "(n/d)*i" (matching MRI: Complex(0, Rational(5,2)) → "(0+(5/2)*i)").
func (c *Complex) Inspect() string {
	re := c.Re.ToS()
	if r, ok := c.Re.(*Rational); ok {
		re = r.Inspect()
	}
	return "(" + re + imagPartInspect(c.Im) + ")"
}
func (c *Complex) Truthy() bool { return true }

// Rational is an exact ratio of two integers (Ruby Rational), held as a
// normalised math/big.Rat — always reduced, with a positive denominator — so
// Rational(4, 2) prints "2/1" and Rational(1, -2) prints "-1/2", matching MRI.
type Rational struct{ R *big.Rat }

func (r *Rational) ToS() string     { return r.R.Num().String() + "/" + r.R.Denom().String() }
func (r *Rational) Inspect() string { return "(" + r.ToS() + ")" }
func (r *Rational) Truthy() bool    { return true }

// imagPart renders the imaginary term with its sign, e.g. "+2i" or "-2.0i". The
// component's own ToS already carries a leading "-" when negative, so the sign
// is taken from it directly (no negation, which keeps Bignum/edge values exact).
// A non-finite Float (Infinity/NaN) is written "*i" so the term stays
// unambiguous, matching MRI ("1+Infinity*i").
func imagPart(im Value) string {
	s := im.ToS()
	tail := "i"
	if f, ok := im.(Float); ok && (math.IsInf(float64(f), 0) || math.IsNaN(float64(f))) {
		tail = "*i"
	}
	if strings.HasPrefix(s, "-") {
		return s + tail
	}
	return "+" + s + tail
}

// imagPartInspect renders the imaginary term for Complex#inspect. A Rational
// imaginary part is parenthesised and multiplied — "+(5/2)*i" / "-(1/2)*i" —
// while other numeric parts match imagPart ("+2i", "-3.0i").
func imagPartInspect(im Value) string {
	r, ok := im.(*Rational)
	if !ok {
		return imagPart(im)
	}
	sign := "+"
	rr := r.R
	if rr.Sign() < 0 {
		sign = "-"
		rr = new(big.Rat).Neg(rr)
	}
	return sign + "(" + rr.Num().String() + "/" + rr.Denom().String() + ")*i"
}

// String is a Ruby string: a mutable, reference-typed byte sequence (always used
// as *String), so aliasing and in-place mutation (<<, []=, replace, the bang
// methods) behave as in Ruby. Frozen marks a string that may not be mutated
// (Hash keys are frozen snapshots; a frozen literal raises on mutation).
//
// Copy-on-write: a String has two representations. An *owned* string holds a
// private, mutable byte slice in b (isView == false). A *view* string instead
// shares an immutable Go string in view (isView == true) and leaves b nil,
// avoiding the substring copy that dominates alloc-heavy paths such as
// String#split. Because Go strings are immutable, a view can never observe a
// mutation of whatever produced it, so views are provably free of source
// aliasing. The first in-place mutation calls ensureOwned, which copies the
// view into a private b and switches the representation; all reads go through
// the Bytes / Str / Len accessors, which work on both representations.
//
// Invariants: exactly one representation is live. When isView is true, view
// holds the content and b is nil; when isView is false, b holds the content and
// view is "".
type String struct {
	b      []byte // owned, mutable bytes (isView == false)
	view   string // shared immutable bytes (isView == true)
	isView bool
	Frozen bool
	// Enc is the encoding name, or "" for the UTF-8 default. Only a non-default
	// (e.g. "ASCII-8BIT") changes behaviour, so existing UTF-8 strings are
	// unaffected.
	Enc string
}

// NewString builds an owned String from a Go string, copying its bytes.
func NewString(s string) *String { return &String{b: []byte(s)} }

// NewStringBytes builds an owned String that takes ownership of b without
// copying it. The caller must not retain or mutate b afterwards.
func NewStringBytes(b []byte) *String { return &String{b: b} }

// NewStringBytesEnc is NewStringBytes with an explicit encoding tag.
func NewStringBytesEnc(b []byte, enc string) *String { return &String{b: b, Enc: enc} }

// NewFrozenStringView builds a frozen copy-on-write view over the immutable Go
// string s. Because it is frozen it never mutates, so the view is permanent and
// serves every read without copying — ideal for interned/AOT string literals.
func NewFrozenStringView(s string) *String { return &String{view: s, isView: true, Frozen: true} }

// fstringTab is the process-wide frozen-string table, MRI's rb_fstring /
// register_fstring (string.c). ONE table serves both of the things that consult
// it, which is not a tidying choice but an observable requirement: under
// `# frozen_string_literal: true`, MRI answers true to `"abc".equal?(-"abc")`,
// so the literal and String#-@ must land on the same object.
//
// It is what makes two `"abc"` literals in two DIFFERENT files the same object
// — ruby/spec language/string_spec.rb, "produce the same object for literals
// with the same content in different files". A per-compilation cache cannot do
// that, because each file is compiled on its own.
//
// The key is the encoding AND the bytes, because two strings deduplicate only
// when both match: ruby/spec's "produce different objects for literals with the
// same content in different files if they have different encodings". Every
// value is frozen, hence immutable, which is what makes sharing one across
// frames, VMs and goroutines safe; the map is mutex-guarded because the VM
// compiles `require`d files while it runs. It only ever grows, as MRI's does
// for literals: it is bounded by the program's text.
var (
	fstringMu  sync.Mutex
	fstringTab = map[string]*String{}
)

// InternFString returns the canonical frozen String for s's content and
// encoding. An already-frozen argument becomes the canonical one itself when
// nothing is registered yet, so `input = "foo".freeze; (-input).equal?(input)`
// holds.
func InternFString(s *String) *String {
	key := s.EncName() + "\x00" + s.Str()
	fstringMu.Lock()
	defer fstringMu.Unlock()
	if v, ok := fstringTab[key]; ok {
		return v
	}
	fs := s
	if !fs.Frozen {
		fs = NewStringBytesEnc(append([]byte(nil), s.Bytes()...), s.Enc)
		fs.Frozen = true
	}
	fstringTab[key] = fs
	return fs
}

// IsFString reports whether s IS the canonical entry of the frozen-string
// table — MRI's RSTRING_FSTR flag. Only identity counts: an equal frozen
// String that lost the race to the table is an ordinary frozen String.
func IsFString(s *String) bool {
	if s == nil || !s.Frozen {
		return false
	}
	key := s.EncName() + "\x00" + s.Str()
	fstringMu.Lock()
	defer fstringMu.Unlock()
	return fstringTab[key] == s
}

// FString is InternFString for a SOURCE LITERAL: the canonical frozen String for
// content s in encoding enc (enc "" is the UTF-8 default). The candidate is a
// copy-on-write view over the Go string the compiler already holds, so a literal
// that wins the table costs no copy of its bytes; one that loses is discarded.
// This is the constant a literal compiles to under
// `# frozen_string_literal: true`: frozen, so vm's OpPushConst shares rather
// than clones it, and interned, so equal literals are the same object.
func FString(s, enc string) *String {
	return InternFString(&String{view: s, isView: true, Frozen: true, Enc: enc})
}

// TakeFrom makes s share o's representation (owned slice or view), used when o
// is a freshly produced, otherwise-discarded String so the transfer is
// zero-copy and cannot alias any live value. Enc and Frozen are left untouched.
func (s *String) TakeFrom(o *String) { s.b, s.view, s.isView = o.b, o.view, o.isView }

// NewStringView builds a copy-on-write String that shares s's immutable bytes
// without copying them. The first in-place mutation transparently materializes
// a private copy (see ensureOwned). Use this for substrings and other reads
// carved out of an already-immutable Go string.
func NewStringView(s string) *String { return &String{view: s, isView: true} }

// NewStringViewEnc is NewStringView carrying an explicit encoding name, for
// results (e.g. String#split pieces) that must inherit their source's encoding
// rather than the UTF-8 default. An empty enc is the UTF-8 default, so this is
// identical to NewStringView there.
func NewStringViewEnc(s, enc string) *String { return &String{view: s, isView: true, Enc: enc} }

// Bytes returns the string's bytes for READ-ONLY use, without copying. Callers
// MUST NOT mutate the returned slice; use MutableBytes for in-place mutation.
// For a view this aliases the underlying immutable Go string, so mutating it
// would corrupt every sibling sharing that source.
func (s *String) Bytes() []byte {
	if s.isView {
		return unsafe.Slice(unsafe.StringData(s.view), len(s.view))
	}
	return s.b
}

// Len returns the string's byte length on either representation.
func (s *String) Len() int {
	if s.isView {
		return len(s.view)
	}
	return len(s.b)
}

// ensureOwned materializes a private, mutable byte slice, converting a view to
// owned. It is idempotent and a no-op on an already-owned string. It does NOT
// check Frozen: mutation methods must raise FrozenError before calling it.
func (s *String) ensureOwned() {
	if s.isView {
		s.b = []byte(s.view)
		s.view = ""
		s.isView = false
	}
}

// MutableBytes returns the owned byte slice for in-place mutation, first
// materializing a private copy if the string is a view. Callers may freely
// mutate the result in place.
func (s *String) MutableBytes() []byte {
	s.ensureOwned()
	return s.b
}

// SetBytes replaces the string's contents with b, taking ownership of it and
// switching to the owned representation.
func (s *String) SetBytes(b []byte) {
	s.b = b
	s.view = ""
	s.isView = false
}

// Str returns the string's contents as a Go string.
func (s *String) Str() string {
	if s.isView {
		return s.view
	}
	return string(s.b)
}

// EncName returns the string's encoding name, defaulting to UTF-8.
func (s *String) EncName() string {
	if s.Enc == "" {
		return "UTF-8"
	}
	return s.Enc
}

// IsBinary reports whether the string is tagged ASCII-8BIT (BINARY), in which
// case it is treated as opaque bytes (length counts bytes, not characters).
func (s *String) IsBinary() bool { return s.Enc == "ASCII-8BIT" }

// Dup returns an unfrozen shallow copy with its own backing array, preserving the
// encoding.
func (s *String) Dup() *String {
	src := s.Bytes()
	b := make([]byte, len(src))
	copy(b, src)
	return &String{b: b, Enc: s.Enc}
}

func (s *String) ToS() string { return s.Str() }
func (s *String) Inspect() string {
	var b strings.Builder
	b.WriteByte('"')
	data := s.Bytes()
	// Only a UTF-8 string decodes multibyte runes and uses \u notation; a binary,
	// US-ASCII or other-encoding string escapes every non-printable byte as \xXX.
	utf8enc := s.Enc == "" || s.Enc == "UTF-8"
	for i := 0; i < len(data); {
		c := data[i]
		// Named escapes, quote/backslash, and `#` before an interpolation sigil are
		// escaped regardless of encoding.
		if esc, ok := inspectNamedEscape[c]; ok {
			b.WriteString(esc)
			i++
			continue
		}
		if c == '#' {
			if i+1 < len(data) && (data[i+1] == '{' || data[i+1] == '$' || data[i+1] == '@') {
				b.WriteString(`\#`)
			} else {
				b.WriteByte('#')
			}
			i++
			continue
		}
		if c >= 0x20 && c < 0x7f { // printable ASCII
			b.WriteByte(c)
			i++
			continue
		}
		// A valid, printable multibyte character (UTF-8 strings only) is kept; a
		// non-printable one is escaped \uXXXX / \u{…}.
		if utf8enc && c >= 0x80 {
			if r, size := utf8.DecodeRune(data[i:]); r != utf8.RuneError || size > 1 {
				if inspectEscapesRune(r) {
					// Every escaped rune (a Cc control or U+2028/U+2029) is in the BMP.
					fmt.Fprintf(&b, `\u%04X`, r)
				} else { // MRI keeps format/space/printable characters verbatim
					b.WriteString(string(r))
				}
				i += size
				continue
			}
		}
		// A control byte (0x00–0x1F, 0x7F) in a UTF-8 string escapes as \uXXXX;
		// everything else — any byte of a binary string, or an invalid UTF-8 byte —
		// escapes as \xXX.
		if utf8enc && c < 0x80 {
			fmt.Fprintf(&b, `\u%04X`, c)
		} else {
			fmt.Fprintf(&b, `\x%02X`, c)
		}
		i++
	}
	b.WriteByte('"')
	return b.String()
}

// Dump returns the String#dump representation: the receiver wrapped in double
// quotes with every non-printable byte, quote, backslash, and interpolation
// sigil replaced by a backslash escape so the result is a valid Ruby String
// literal that reproduces the receiver. It differs from Inspect in that a UTF-8
// multibyte character is always escaped (\uXXXX up to U+FFFF, \u{XXXX…} above)
// rather than kept verbatim, and a single-byte control (0x00–0x1F, 0x7F) escapes
// as \xHH rather than \uXXXX. When the encoding is not ASCII-compatible the
// literal is followed by .force_encoding("NAME"), matching MRI.
func (s *String) Dump() string {
	var b strings.Builder
	b.WriteByte('"')
	data := s.Bytes()
	utf8enc := s.Enc == "" || s.Enc == "UTF-8"
	for i := 0; i < len(data); {
		c := data[i]
		if esc, ok := inspectNamedEscape[c]; ok {
			b.WriteString(esc)
			i++
			continue
		}
		if c == '#' {
			if i+1 < len(data) && (data[i+1] == '{' || data[i+1] == '$' || data[i+1] == '@') {
				b.WriteString(`\#`)
			} else {
				b.WriteByte('#')
			}
			i++
			continue
		}
		if c >= 0x20 && c < 0x7f { // printable ASCII, kept verbatim
			b.WriteByte(c)
			i++
			continue
		}
		// A UTF-8 multibyte character always escapes to \u notation (upper-case
		// hex): \uXXXX in the BMP, \u{XXXXXX} above it.
		if utf8enc && c >= 0x80 {
			if r, size := utf8.DecodeRune(data[i:]); r != utf8.RuneError || size > 1 {
				if r > 0xFFFF {
					fmt.Fprintf(&b, `\u{%X}`, r)
				} else {
					fmt.Fprintf(&b, `\u%04X`, r)
				}
				i += size
				continue
			}
		}
		// Every other non-printable byte — a single-byte control in any encoding,
		// a high byte of a non-UTF-8 string, or an invalid UTF-8 byte — escapes as
		// \xHH with upper-case hex.
		fmt.Fprintf(&b, `\x%02X`, c)
		i++
	}
	b.WriteByte('"')
	if !asciiCompatibleEnc(s.EncName()) {
		b.WriteString(`.force_encoding("` + s.EncName() + `")`)
	}
	return b.String()
}

// asciiCompatibleEnc reports whether an encoding shares the ASCII code points in
// their usual single-byte positions, as MRI's rb_enc_asciicompat does. Only the
// wide fixed-width Unicode encodings (UTF-16/UTF-32 families) are not compatible;
// String#dump appends .force_encoding for those.
func asciiCompatibleEnc(name string) bool {
	return !strings.HasPrefix(name, "UTF-16") && !strings.HasPrefix(name, "UTF-32")
}

// inspectNamedEscape maps the control bytes String#inspect renders with a named
// backslash escape, in every encoding.
var inspectNamedEscape = map[byte]string{
	'"': `\"`, '\\': `\\`,
	0x07: `\a`, 0x08: `\b`, 0x09: `\t`, 0x0a: `\n`,
	0x0b: `\v`, 0x0c: `\f`, 0x0d: `\r`, 0x1b: `\e`,
}

// inspectEscapesRune reports whether String#inspect escapes a decoded rune with
// \u notation rather than emitting it verbatim: MRI escapes control characters
// (Cc) and the line/paragraph separators (U+2028/U+2029), keeping every other
// character — including format characters (Cf) and non-ASCII spaces (Zs).
func inspectEscapesRune(r rune) bool {
	return unicode.IsControl(r) || r == 0x2028 || r == 0x2029
}

func (s *String) Truthy() bool { return true }

// Symbol is an interned name (:foo). It is an immutable value type, so equality
// and use as a hash key are just value comparison.
type Symbol string

func (s Symbol) ToS() string { return string(s) }
func (s Symbol) Inspect() string {
	if isPlainSymbol(string(s)) {
		return ":" + string(s)
	}
	// A symbol that is not a bare identifier/operator is quoted like a string.
	return ":" + NewString(string(s)).Inspect()
}
func (s Symbol) Truthy() bool { return true }

// symbol type classes, mirroring MRI's ID_* categories. They differ only in
// which trailing suffixes an identifier body may carry: a local or constant name
// admits a single `=` (attribute-setter), while a global/instance/class name
// admits neither `=` nor `?`/`!`.
const (
	symLocal = iota
	symConst
	symGlobal
	symInstance
	symClass
)

// isPlainSymbol reports whether s prints as a bare `:name` rather than a quoted
// `:"…"`. It mirrors MRI's rb_enc_symname_type (a symbol prints bare exactly when
// that returns a type other than -1): an operator method name, or an identifier
// optionally prefixed by `@`/`@@`/`$` (with a special-global-variable form for
// `$`) and optionally suffixed by `?`/`!`/`=` as the class permits. Any byte
// >= 0x80 of a valid-UTF-8 body counts as an identifier character, so non-ASCII
// letters print bare (`:äöü`); a body that is not valid UTF-8 (e.g. a binary
// byte string) is always quoted.
func isPlainSymbol(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	e := len(s)
	m := 0
	class := symLocal
	switch c := s[0]; {
	case c == '$':
		if isSpecialGlobalName(s[1:]) {
			return true
		}
		m, class = 1, symGlobal
	case c == '@':
		m, class = 1, symInstance
		if m < e && s[m] == '@' {
			m, class = 2, symClass
		}
	case c == '<':
		m = 1
		if m < e {
			switch s[m] {
			case '<':
				m++
			case '=':
				m++
				if m < e && s[m] == '>' {
					m++
				}
			}
		}
		return m == e
	case c == '>':
		m = 1
		if m < e && (s[m] == '>' || s[m] == '=') {
			m++
		}
		return m == e
	case c == '=':
		m = 1
		if m >= e {
			return false
		}
		switch s[m] {
		case '~':
			m++
		case '=':
			m++
			if m < e && s[m] == '=' {
				m++
			}
		default:
			return false
		}
		return m == e
	case c == '*':
		m = 1
		if m < e && s[m] == '*' {
			m++
		}
		return m == e
	case c == '+' || c == '-':
		m = 1
		if m < e && s[m] == '@' {
			m++
		}
		return m == e
	case c == '|' || c == '^' || c == '&' || c == '/' || c == '%' || c == '~' || c == '`':
		return e == 1
	case c == '[':
		m = 1
		if m >= e || s[m] != ']' {
			return false
		}
		m++
		if m < e && s[m] == '=' {
			m++
		}
		return m == e
	case c == '!':
		if e == 1 {
			return true
		}
		return e == 2 && (s[1] == '=' || s[1] == '~')
	default:
		if c >= 'A' && c <= 'Z' {
			class = symConst
		}
	}
	// Identifier body (for a bare name, or following a @/@@/$ prefix).
	if m >= e || !isSymIdentStart(s[m]) {
		return false
	}
	for m++; m < e && isSymIdentChar(s[m]); m++ {
	}
	if m >= e {
		return true
	}
	switch s[m] {
	case '!', '?':
		if class == symGlobal || class == symInstance || class == symClass {
			return false
		}
		m++
	case '=':
		if class != symLocal && class != symConst {
			return false
		}
		m++
	default:
		return false
	}
	return m == e
}

// isSymLabel reports whether s prints as a bare hash label `name:` (Ruby 3.4+
// hash inspect) rather than a quoted label `"name":`. This is stricter than
// isPlainSymbol: only a local or constant identifier with an optional single
// trailing `?` or `!` qualifies — operator names, `@`/`@@`/`$`-prefixed names,
// and attribute-setter (`=`) names are all quoted.
func isSymLabel(s string) bool {
	if s == "" || !utf8.ValidString(s) || !isSymIdentStart(s[0]) {
		return false
	}
	i := 1
	for ; i < len(s) && isSymIdentChar(s[i]); i++ {
	}
	if i == len(s) {
		return true
	}
	return i == len(s)-1 && (s[i] == '?' || s[i] == '!')
}

// isSymIdentStart reports whether c may begin a symbol identifier body: an ASCII
// letter or underscore, or any byte of a (valid-UTF-8) multibyte character.
func isSymIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

// isSymIdentChar reports whether c may continue a symbol identifier body: an
// identifier start, or an ASCII digit.
func isSymIdentChar(c byte) bool {
	return isSymIdentStart(c) || (c >= '0' && c <= '9')
}

// isSpecialGlobalName reports whether s (the text after a leading `$`) is one of
// MRI's special global-variable names, which print bare: a single punctuation
// character from a fixed set (`$~`, `$&`, `$'`, `$+`, `$0`, …), `$-` followed by
// exactly one identifier character (`$-w`), or a run of digits with no leading
// zero (`$1234`). It mirrors MRI's is_special_global_name.
func isSpecialGlobalName(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case '~', '*', '$', '?', '!', '@', '/', '\\', ';', ',', '.', '=', ':',
		'<', '>', '"', '&', '`', '\'', '+', '0':
		return len(s) == 1
	case '-':
		if len(s) < 2 || !isSymIdentChar(s[1]) {
			return false
		}
		if s[1] < 0x80 {
			return len(s) == 2
		}
		_, sz := utf8.DecodeRuneInString(s[1:])
		return 1+sz == len(s)
	default:
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		return true
	}
}

// Array is a mutable, ordered list. It is a reference type (used as *Array), so
// aliasing and in-place mutation (push, []=) behave as in Ruby.
type Array struct {
	Elems  []Value
	Frozen bool
}

func (a *Array) repr() string {
	if !ReprEnter(a) {
		return "[...]" // a is nested inside itself
	}
	defer ReprLeave(a)
	var b strings.Builder
	b.WriteByte('[')
	for i, e := range a.Elems {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(e.Inspect())
	}
	b.WriteByte(']')
	return b.String()
}
func (a *Array) ToS() string     { return a.repr() }
func (a *Array) Inspect() string { return a.repr() }
func (a *Array) Truthy() bool    { return true }

// NewArray returns an *Array whose backing slice holds elems. Calling it with
// a spread slice (NewArray(xs...)) passes xs through unchanged — the array
// shares that backing slice, exactly like &Array{Elems: xs} — while calling it
// with individual arguments (NewArray(a, b)) allocates a fresh slice, exactly
// like &Array{Elems: []Value{a, b}}. It is the single construction chokepoint
// for arrays entering a Value, so the migration to a tagged-struct Value can be
// localised here (compare NewString / NewHash).
func NewArray(elems ...Value) *Array { return &Array{Elems: elems} }

// NewArrayFromSlice returns an *Array that shares (does not copy) the given
// backing slice, exactly like &Array{Elems: elems}. Use it for the aliasing
// case — a named slice, a make(...) that is filled in place, or an append
// result — where NewArray(elems...) would read awkwardly. Aliasing semantics
// are identical to the composite literal.
func NewArrayFromSlice(elems []Value) *Array { return &Array{Elems: elems} }

// Hash is an insertion-ordered map (as in Ruby). Keys are normalised by hashKey:
// a String keys by its byte content (Ruby dups+freezes string keys, so a stored
// key is a frozen snapshot), every other value keys by itself — value types by
// value, reference types by identity. It is a reference type.
//
// String keys take a dedicated allocation-free fast path: they live in strVals,
// a map[string]*strEntry keyed by byte content, rather than in the general
// map[any]Value (vals). This matters because the general path routes a String
// key through hashKey, which returns an `any` — and once a []byte→string
// conversion is boxed into an interface the compiler can no longer elide it, so
// every Get/Set copied the key bytes. Reading and overwriting through strVals
// uses `h.strVals[string(b)]` directly, a form the compiler DOES elide (map
// index and map delete of a string([]byte) allocate nothing), and the *strEntry
// indirection lets an overwrite mutate the value in place without re-storing the
// key (a bare `m[string(b)] = v` would allocate the key string every time). Only
// a genuine first insert allocates: the owned key string plus the frozen key
// snapshot Ruby semantics require. strVals is nil until the first String key is
// inserted; nil-map reads are safe, so Get/repr need no guard.
type Hash struct {
	Keys    []Value              // insertion order (string keys held as frozen snapshots)
	strVals map[string]*strEntry // String keys, content-addressed (allocation-free hot path)
	vals    map[any]Value
	// keyBucket maps a stored user-object key (snapshot) to the customBucket it
	// hashes to, so reuseBucket can find an #eql? sibling and collapse it to the
	// same entry. Only populated for keys routed through CustomKeyHook; lazily
	// created on first such insertion.
	keyBucket map[Value]customBucket
	// Default is the value returned for a missing key (Hash.new(default)); nil
	// means none. DefaultProc, when set, is a Proc (held as a Value to avoid an
	// import cycle) called with (hash, key) on a miss (Hash.new { … }); it takes
	// precedence over Default. Both nil ⇒ a missing key reads as nil.
	Default     Value
	DefaultProc Value
	// Identity, set by Hash#compare_by_identity, switches key comparison from the
	// content-addressed default (two #eql? values coincide) to object identity:
	// distinct objects with equal content become distinct keys, while immediate
	// values (Integer/Symbol/…) still compare by value since they are singletons.
	// When set, the strVals fast path is bypassed and hashKey returns the key
	// object itself so the backing map compares by Go pointer identity.
	Identity bool
	// Frozen marks the Hash as frozen (Hash#freeze); an in-place mutator raises
	// FrozenError. Default false, so ordinary hashes are unaffected.
	Frozen bool
	// Ruby2Keywords flags a hash built by Hash.ruby2_keywords_hash, marking it as
	// a keyword-argument hash for `*args`-style forwarding (reported by
	// Hash.ruby2_keywords_hash?). Default false.
	Ruby2Keywords bool
}

// strKey is the comparable map key for a Ruby String, distinct from a Symbol of
// the same name (different dynamic type ⇒ no collision in an `any` map key). It
// is still used when a String appears *inside* an Array/Hash key, where hashKey
// serialises it recursively; top-level String keys use the strVals fast path.
type strKey string

// strEntry boxes a String-keyed value so an overwrite can mutate v in place
// (h.strVals[string(b)].v = v) without re-storing — and thus re-allocating — the
// key string. See the Hash doc comment.
type strEntry struct{ v Value }

// strContentKey reports whether k is a String key (directly, or a KeyUnwrapper
// wrapping a String — e.g. an instance of a user subclass of String) and returns
// its content bytes for READ-ONLY use. A String key routes through the strVals
// fast path; every other key (including a wrapper that unwraps to a non-String)
// returns ok=false and takes the general hashKey path. Symbols are deliberately
// excluded: :a and "a" are distinct Ruby keys.
func strContentKey(k Value) ([]byte, bool) {
	if u, ok := k.(KeyUnwrapper); ok {
		if v, wrapped := u.HashUnwrap(); wrapped {
			k = v
		}
	}
	if s, ok := k.(*String); ok {
		return s.Bytes(), true
	}
	return nil, false
}

// strFast reports the String fast-path content bytes for k, but only when the
// hash uses the default (content) comparison. In compare_by_identity mode every
// key — String included — must route through the general hashKey path so it is
// keyed by object identity, so strFast reports ok=false and the fast path is
// skipped.
func (h *Hash) strFast(k Value) ([]byte, bool) {
	if h.Identity {
		return nil, false
	}
	return strContentKey(k)
}

// snapshot returns the value remembered in Keys for k. In compare_by_identity
// mode the key is stored as-is so its object identity (used as the map key) is
// preserved for iteration and later lookups; otherwise it defers to snapshotKey,
// which freezes a String copy.
func (h *Hash) snapshot(k Value) Value {
	if h.Identity {
		return k
	}
	return snapshotKey(k)
}

// CompareByIdentity switches the hash into identity comparison mode, rehashing
// any existing entries so they remain reachable by their original key objects.
// Calling it on a hash already in identity mode is a no-op.
func (h *Hash) CompareByIdentity() {
	if h.Identity {
		return
	}
	keys := h.Keys
	vals := make([]Value, len(keys))
	for i, k := range keys {
		vals[i] = h.value(k)
	}
	h.Keys = nil
	h.vals = map[any]Value{}
	h.strVals = nil
	h.keyBucket = nil
	h.Identity = true
	for i, k := range keys {
		h.Set(k, vals[i])
	}
}

// storedValue returns the value currently held for a stored key object, using
// the identity-keyed bucket map for custom keys so it stays correct even when the
// key's #hash has since changed (unlike value(), which recomputes the hash).
func (h *Hash) storedValue(k Value) Value {
	if b, ok := strContentKey(k); ok {
		if e := h.strVals[string(b)]; e != nil {
			return e.v
		}
	}
	if cb, ok := h.keyBucket[k]; ok {
		return h.vals[cb]
	}
	// A plain user object is stored under its own interface as the map key
	// (hashKey's identity fallback). Look that up directly, before recomputing
	// hashKey — a key that has since gained a custom #hash would otherwise route
	// to a different, empty bucket and yield a nil value.
	if v, ok := h.vals[k]; ok {
		return v
	}
	return h.vals[h.hashKey(k)]
}

// Rehash rebuilds the internal tables from the current key objects, so a key
// whose #hash changed becomes reachable again and any keys that have since become
// #eql? collapse to the first inserted (Hash#rehash). Values are recovered
// through storedValue, then each key is re-inserted in insertion order — which
// re-invokes the custom-key hook (Ruby #hash) for each key.
func (h *Hash) Rehash() {
	keys := h.Keys
	vals := make([]Value, len(keys))
	for i, k := range keys {
		vals[i] = h.storedValue(k)
	}
	h.Keys = nil
	h.vals = map[any]Value{}
	h.strVals = nil
	h.keyBucket = nil
	for i, k := range keys {
		h.Set(k, vals[i])
	}
}

// ReplaceWith discards every entry of h and copies the contents, default value,
// default proc and compare_by_identity flag of o, backing Hash#replace. The flag
// is taken from o (so replace both transfers and clears identity mode).
func (h *Hash) ReplaceWith(o *Hash) {
	keys := o.Keys
	vals := make([]Value, len(keys))
	for i, k := range keys {
		vals[i] = o.value(k)
	}
	h.Keys = nil
	h.vals = map[any]Value{}
	h.strVals = nil
	h.keyBucket = nil
	h.Identity = o.Identity
	h.Default = o.Default
	h.DefaultProc = o.DefaultProc
	for i, k := range keys {
		h.Set(k, vals[i])
	}
}

// hashKey normalises a key to its comparable map form.
// KeyUnwrapper is implemented by a wrapper around a built-in value (an instance
// of a user subclass of String/Array/Hash) so that, used as a Hash key, it hashes
// and compares as the value it wraps rather than by object identity. Defined here
// (not in the vm package) to keep the hash key logic free of an import cycle.
type KeyUnwrapper interface {
	HashUnwrap() (Value, bool)
}

// CustomKeyHook lets the vm package supply Ruby-level hash/eql? semantics for a
// key that is neither a plain value type nor a built-in subclass — i.e. a user
// object that overrides #hash and #eql?. Given such a key it returns the int64
// the object's #hash method yields and a predicate that reports whether a stored
// key is #eql? to it; ok is false for any key that should keep identity-based
// behaviour (the default Object#hash/#eql?). Set once by the VM at construction;
// nil in tests that never build a VM (then every object key uses identity).
var CustomKeyHook func(k Value) (rubyHash int64, eql func(stored Value) bool, ok bool)

// customBucket is the comparable map key minted for a user object whose #hash and
// #eql? are overridden. seq disambiguates distinct (not #eql?) objects that share
// a #hash value; reuseBucket assigns matching keys the same bucket so #eql? keys
// collapse to one entry exactly as MRI's open-addressed table would.
type customBucket struct {
	hash int64
	seq  int
}

// hashKey normalises a key to its comparable map form. Plain value types and the
// recursively content-addressable collections (Array/Hash) reduce to a content
// key so that #eql? values coincide; a user object with an overridden #hash/#eql?
// is routed through CustomKeyHook and reuseBucket so it follows Ruby semantics
// rather than Go pointer identity.
func (h *Hash) hashKey(k Value) any {
	// In compare_by_identity mode the key object itself is the comparable map key,
	// so the backing map distinguishes entries by Go pointer (reference types) or
	// value (immediates) rather than by content. This is checked before every other
	// normalisation — including the CustomKeyHook walk — because identity mode must
	// not call the key's #hash/#eql?.
	if h.Identity {
		return k
	}
	if u, ok := k.(KeyUnwrapper); ok {
		if v, wrapped := u.HashUnwrap(); wrapped {
			k = v
		}
	}
	switch kk := k.(type) {
	case *String:
		return strKey(kk.Bytes())
	// Immediate value types are their own comparable key: Ruby fixnums, floats,
	// symbols, true/false and nil hash and compare by value (1.eql?(1),
	// :a.eql?(:a)), and none can be subclassed to override #hash, so they never
	// need the CustomKeyHook / #hash-method walk below. We return the *already
	// boxed* incoming k (not the concrete kk) so the map key is the interface we
	// were handed: interface→any is a no-op copy, whereas returning kk re-boxes
	// the concrete value into a fresh any — one allocation per Get AND per Set on
	// an Integer- or Symbol-keyed Hash. The stored key compares byte-identically
	// either way (map keys compare by dynamic type + value), so semantics are
	// unchanged; this only removes the re-box.
	case Integer:
		return k
	case Float:
		return k
	case Symbol:
		return k
	case Bool:
		return k
	case Nil:
		return k
	case *Bignum:
		return "\x00big:" + kk.I.String()
	case *Array:
		var b strings.Builder
		b.WriteString("\x00arr:")
		for _, e := range kk.Elems {
			fmt.Fprintf(&b, "%v\x01", h.hashKey(e))
		}
		return b.String()
	case *Hash:
		var b strings.Builder
		b.WriteString("\x00hsh:")
		for _, e := range kk.Keys {
			v, _ := kk.Get(e)
			fmt.Fprintf(&b, "%v\x02%v\x01", h.hashKey(e), h.valKey(v))
		}
		return b.String()
	}
	if CustomKeyHook != nil {
		if rh, eql, ok := CustomKeyHook(k); ok {
			return h.reuseBucket(rh, eql)
		}
	}
	return k
}

// valKey is the content key for a value appearing on the *value* side of a nested
// Hash that is itself used as a Hash key. It reuses hashKey so the serialisation
// is consistent (two #eql? nested hashes produce the same key string).
func (h *Hash) valKey(v Value) any { return h.hashKey(v) }

// reuseBucket returns the customBucket for a user object with Ruby hash rh and
// #eql? predicate eql: if an existing key in this hash is #eql?, its bucket is
// reused (so the new key updates that entry); otherwise a fresh seq is minted at
// the same hash so non-#eql? collisions stay distinct.
func (h *Hash) reuseBucket(rh int64, eql func(Value) bool) customBucket {
	maxSeq := -1
	for _, key := range h.Keys {
		cb, ok := h.keyBucket[key]
		if !ok || cb.hash != rh {
			continue
		}
		if eql(key) {
			return cb
		}
		if cb.seq > maxSeq {
			maxSeq = cb.seq
		}
	}
	return customBucket{hash: rh, seq: maxSeq + 1}
}

// snapshotKey is the value remembered in Keys for iteration/inspect: a string
// key is stored as a frozen copy so mutating the original does not change it.
func snapshotKey(k Value) Value {
	if s, ok := k.(*String); ok {
		d := s.Dup()
		d.Frozen = true
		return d
	}
	return k
}

// NewHash returns an empty hash.
func NewHash() *Hash { return &Hash{vals: map[any]Value{}} }

// NewHashCap returns an empty hash whose backing map and key slice are pre-sized
// for about n entries, so a bulk builder (e.g. JSON.parse of a known-width
// object) fills it without re-growing. A negative n behaves like NewHash.
func NewHashCap(n int) *Hash {
	if n < 0 {
		n = 0
	}
	// Bulk builders that size a hash (JSON.parse, JWT decode) fill it with
	// string keys, so the fast-path map is what needs pre-sizing.
	return &Hash{
		vals:    map[any]Value{},
		strVals: make(map[string]*strEntry, n),
		Keys:    make([]Value, 0, n),
	}
}

// Get returns the value for k and whether it is present. A String key resolves
// through the allocation-free strVals fast path; every other key type takes the
// general hashKey path.
func (h *Hash) Get(k Value) (Value, bool) {
	if b, ok := h.strFast(k); ok {
		if e := h.strVals[string(b)]; e != nil { // string(b) elided: no copy
			return e.v, true
		}
		return nil, false
	}
	v, ok := h.vals[h.hashKey(k)]
	return v, ok
}

// Set inserts or updates k→v, preserving first-insertion order. A String key
// takes the strVals fast path: an overwrite mutates the stored entry in place
// (no allocation), and only a genuine insert dups+freezes the key snapshot and
// allocates the owned key string.
func (h *Hash) Set(k, v Value) {
	if b, ok := h.strFast(k); ok {
		if e := h.strVals[string(b)]; e != nil { // overwrite: string(b) elided
			e.v = v
			return
		}
		if h.strVals == nil {
			h.strVals = map[string]*strEntry{}
		}
		h.Keys = append(h.Keys, snapshotKey(k))
		h.strVals[string(b)] = &strEntry{v: v} // insert: allocates the owned key
		return
	}
	hk := h.hashKey(k)
	if _, ok := h.vals[hk]; !ok {
		snap := h.snapshot(k)
		h.Keys = append(h.Keys, snap)
		if cb, isCustom := hk.(customBucket); isCustom {
			if h.keyBucket == nil {
				h.keyBucket = map[Value]customBucket{}
			}
			h.keyBucket[snap] = cb
		}
	}
	h.vals[hk] = v
}

// value returns the stored value for a key already known to be present (used by
// repr while iterating Keys, so the entry always exists), dispatching to the same
// fast path as Get.
func (h *Hash) value(k Value) Value {
	if b, ok := h.strFast(k); ok {
		return h.strVals[string(b)].v
	}
	return h.vals[h.hashKey(k)]
}

// Len returns the number of entries.
func (h *Hash) Len() int { return len(h.Keys) }

// Clear removes every entry, leaving an empty hash (the Default/DefaultProc are
// kept, as in MRI).
func (h *Hash) Clear() {
	h.Keys = nil
	h.vals = map[any]Value{}
	h.strVals = nil
	h.keyBucket = nil
}

// Delete removes k, returning its value and whether it was present. A String key
// is removed from the strVals fast path (and its snapshot from Keys); every other
// key type takes the general hashKey path.
func (h *Hash) Delete(k Value) (Value, bool) {
	if b, ok := h.strFast(k); ok {
		e := h.strVals[string(b)]
		if e == nil {
			return NilV, false
		}
		sk := string(b)
		delete(h.strVals, sk) // string(b) elided
		for i, key := range h.Keys {
			if kb, isStr := strContentKey(key); isStr && string(kb) == sk {
				h.Keys = append(h.Keys[:i], h.Keys[i+1:]...)
				break
			}
		}
		return e.v, true
	}
	hk := h.hashKey(k)
	v, ok := h.vals[hk]
	if !ok {
		return NilV, false
	}
	delete(h.vals, hk)
	for i, key := range h.Keys {
		if h.hashKey(key) == hk {
			if h.keyBucket != nil {
				delete(h.keyBucket, key)
			}
			h.Keys = append(h.Keys[:i], h.Keys[i+1:]...)
			break
		}
	}
	return v, true
}

func (h *Hash) repr() string {
	if len(h.Keys) == 0 {
		return "{}"
	}
	if !ReprEnter(h) {
		return "{...}" // h is nested inside itself
	}
	defer ReprLeave(h)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range h.Keys {
		if i > 0 {
			b.WriteString(", ")
		}
		v := h.value(k)
		// Ruby 4.0 (since 3.4) inspect: symbol keys use the label form
		// `name: value`; all other keys use `key => value` with spaces.
		if sym, ok := k.(Symbol); ok {
			// A label-shaped symbol key uses the bare label `name:`; one that
			// needs quoting uses the quoted label `"name":`.
			if isSymLabel(string(sym)) {
				b.WriteString(string(sym) + ": " + v.Inspect())
			} else {
				b.WriteString(NewString(string(sym)).Inspect() + ": " + v.Inspect())
			}
		} else {
			b.WriteString(k.Inspect() + " => " + v.Inspect())
		}
	}
	b.WriteByte('}')
	return b.String()
}
func (h *Hash) ToS() string     { return h.repr() }
func (h *Hash) Inspect() string { return h.repr() }
func (h *Hash) Truthy() bool    { return true }

// Range is Lo..Hi (Exclusive ? "...". A reference type; its bounds never change
// after construction.
//
// Frozen is Ruby's frozen flag. MRI 3.0+ freezes every Range whose class is
// exactly Range when range_init builds it (range.c: `if (CLASS_OF(range) ==
// rb_cRange) rb_obj_freeze(range);`) -- a literal, Range.new, rb_range_new and a
// Marshal load alike -- so NewRange sets it. It is a flag and not a constant
// because #dup copies a Range WITHOUT its frozen state (rb_obj_dup), and
// `(1..2).dup.frozen?` is false on 4.0.10; a Range subclass instance is an
// RObject wrapping a Range and carries its own (unset) flag there.
type Range struct {
	Lo, Hi    Value
	Exclusive bool
	Frozen    bool
}

func (r *Range) sep() string {
	if r.Exclusive {
		return "..."
	}
	return ".."
}
func (r *Range) ToS() string { return rangeEnd(r.Lo) + r.sep() + rangeEnd(r.Hi) }

// Inspect mirrors MRI's range_inspect: a nil bound normally renders empty, but
// when BOTH bounds are nil each is shown as "nil" — so (nil..nil).inspect is
// "nil..nil" while (1..).inspect stays "1.." and (..1).inspect stays "..1". The
// rule (per MRI) is: show begin when begin is non-nil OR end is nil; show end
// when begin is nil OR end is non-nil.
func (r *Range) Inspect() string {
	_, begNil := r.Lo.(Nil)
	_, endNil := r.Hi.(Nil)
	beg, end := "", ""
	if !begNil || endNil {
		beg = r.Lo.Inspect()
	}
	if begNil || !endNil {
		end = r.Hi.Inspect()
	}
	return beg + r.sep() + end
}

// rangeEnd renders one endpoint for #to_s, or "" for a nil (beginless/endless)
// bound — MRI's range_to_s applies rb_obj_as_string (i.e. #to_s) to each bound,
// so nil.to_s = "" and (nil..nil).to_s = "..".
func rangeEnd(v Value) string {
	if _, ok := v.(Nil); ok {
		return ""
	}
	return v.ToS()
}
func (r *Range) Truthy() bool { return true }

// NewRange returns a frozen *Range spanning lo..hi (exclusive of hi when
// exclusive is true). It is the construction chokepoint for ranges entering a
// Value, mirroring NewArray, and it freezes as MRI's range_init does for the
// Range class itself.
func NewRange(lo, hi Value, exclusive bool) *Range {
	return &Range{Lo: lo, Hi: hi, Exclusive: exclusive, Frozen: true}
}

// Bool is true or false.
type Bool bool

func (b Bool) ToS() string {
	if b {
		return "true"
	}
	return "false"
}
func (b Bool) Inspect() string { return b.ToS() }
func (b Bool) Truthy() bool    { return bool(b) }

// Nil is the single nil value.
type Nil struct{}

func (Nil) ToS() string     { return "" }
func (Nil) Inspect() string { return "nil" }
func (Nil) Truthy() bool    { return false }

// Singletons shared across the VM.
var (
	True  = Bool(true)
	False = Bool(false)
	NilV  = Nil{}
)

// NilVal returns the single Ruby nil value. (It cannot be named Nil — that is
// the value type; the name follows the IntValue / SymVal constructor style.)
//
// It is the constructor half of the nil seam used by the eventual migration of
// Value from an interface to a concrete tagged struct (plan-rbgo.md §4). A
// tagged-struct Value can never be a Go nil, so code that today produces an
// "absent Value" as the untyped nil must instead produce the nil object. Using
// NilVal() at those sites now — while Value is still an interface — is behaviour
// neutral (it yields NilV, the same singleton the interpreter already uses for
// Ruby nil) and lets the representation flip swap this one function's body
// rather than every call site.
func NilVal() Value { return NilV }

// IsNil reports whether v is the Ruby nil value or an absent (Go nil) Value.
//
// It is the predicate half of the nil seam. Today, while Value is an interface,
// a Value can be Go-nil (an "absent" sentinel) or hold the Nil singleton; both
// read as nil, so IsNil folds them together. After Value becomes a tagged
// struct — where a Go-nil Value no longer exists and nil is a tag — this
// function's body changes to a single tag check while its call sites stay put.
//
// Comparing v against NilV never panics: NilV's dynamic type (Nil) is
// comparable, so a v holding any other dynamic type simply compares unequal.
func IsNil(v Value) bool { return v == nil || v == NilV }

// Main is the top-level self ("main" object) used while executing the program
// body. It is a real object with its own instance-variable table, so top-level
// @ivars persist (and are shared with top-level method bodies, whose self is
// also main).
type Main struct{ ivars map[string]Value }

// NewMain returns the top-level self with an empty instance-variable table.
func NewMain() *Main { return &Main{ivars: map[string]Value{}} }

func (m *Main) ToS() string     { return "main" }
func (m *Main) Inspect() string { return "main" }
func (m *Main) Truthy() bool    { return true }

// IvarTable exposes main's instance variables to the VM.
func (m *Main) IvarTable() map[string]Value { return m.ivars }
