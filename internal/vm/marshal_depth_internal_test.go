package vm

import (
	"fmt"
	"runtime/debug"
	"testing"
)

// marshalDepthStackLimit is the Go stack the depth tests run under: a quarter
// of the 250 MB default of a 32-bit target. A nesting record kind that costs
// so much Go stack per level that maxMarshalDepth of it overflows this limit
// dies with "fatal error: stack overflow" here instead of raising, which fails
// the test run as loudly as possible.
const marshalDepthStackLimit = 64 << 20

// TestMarshalLoadDepthIsBounded asserts that every record kind which nests
// another record raises a rescuable SystemStackError one level past
// maxMarshalDepth, and that the stream one level shallower still loads.
//
// Before the bound, rbgo accepted any depth up to about 3 million nested
// records and then died with Go's unrecoverable "fatal error: stack overflow".
// MRI 4.0.10, measured on nested arrays: 50000 loads, 60000 raises
// SystemStackError "stack level too deep".
func TestMarshalLoadDepthIsBounded(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(marshalDepthStackLimit))
	src := fmt.Sprintf(`$max = %d
module M; end
class A; end
S = Struct.new(:a)
class X < Array; end
class U; def marshal_load(x); end; end
class D; def _load_data(x); end; end
# Each kind is [prefix of the first level, prefix of every later level, tail].
# A stream of n levels holds n nesting records, then the tail: n+1 records
# read by nested readObject calls. Symbols :A / :@a are registered by the first
# level and referenced (;\x00 / ;\x06) by the later ones.
kinds = {
  "array"     => ["[\x06", "[\x06", "0"],
  "hash"      => ["{\x06i\x00", "{\x06i\x00", "0"],
  "ivar"      => ["I", "I", "0"],
  "extend"    => ["e:\x06M", "e;\x00", "0"],
  "object"    => ["o:\x06A\x06:\x07@a", "o;\x00\x06;\x06", "0"],
  "struct"    => ["S:\x06S\x06:\x06a", "S;\x00\x06;\x06", "0"],
  "userclass" => ["C:\x06X[\x06", "C;\x00[\x06", "0"],
  "usermarshal" => ["U:\x06U", "U;\x00", "0"],
  "data"      => ["d:\x06D", "d;\x00", "0"],
  "ivarvalue" => ["I\"\x00\x06:\x07@a", "I\"\x00\x06;\x00", "0"],
  # A record reaching the next one through an 'I'-wrapped symbol's ivar list:
  # an object whose class name's ivar value is the next object, and an ivar key
  # whose own ivar value is the next record. The fourth element closes each
  # level after the tail.
  "objsym"    => ["oI:\x06A\x06:\x06E", "oI:\x06A\x06:\x06E", "0", "\x00"],
  "ivarkey"   => ["I[\x00\x06I:\x06E\x06:\x06E", "I[\x00\x06I:\x06E\x06:\x06E", "0", "T"],
}
def stream(kind, n)
  first, rest, tail, close = kind
  tail += "\x00" * n if first == "I"
  tail += close * n if close
  ("\x04\b" + first + rest * (n - 1) + tail).b
end
kinds.each do |name, kind|
  begin
    Marshal.load(stream(kind, $max))
    puts "#{name}: loaded past the limit"
  rescue SystemStackError => e
    puts "#{name}: #{e.class}: #{e.message}"
  end
end
v = Marshal.load(stream(kinds["array"], $max - 1))
d = 0
while v.is_a?(Array)
  d += 1
  v = v[0]
end
puts "array at limit: depth #{d}"
# Symbol keys nest without a readObject between them: the ivar list of an
# 'I'-wrapped symbol has a symbol key that may carry its own ivar list. n nested
# keys read n nested symbol ivar lists (the outermost list belongs to the 'I'
# record, a record level), counted against $maxsym, not $max.
$maxsym = %d
def symkeys(n)
  ("\x04\bI:\x06A\x06" + "I:\x06E\x06" * n + ":\x06E" + "T" * (n + 1)).b
end
begin
  Marshal.load(symkeys($maxsym + 1))
  puts "symkeys: loaded past the limit"
rescue SystemStackError => e
  puts "symkeys: #{e.class}: #{e.message}"
end
puts "symkeys at limit: #{Marshal.load(symkeys($maxsym)).inspect}"
# At the deepest key the list's value is an object whose class name is itself
# an 'I'-wrapped symbol: its list is entered from readSymbol, not as a nested
# key, and is refused on entry. Unrefused, the load would go on to raise
# ArgumentError for the undefined class B.
begin
  s = symkeys($maxsym)
  i = s.index("T")
  Marshal.load((s[0, i] + "oI:\x06B\x06:\x06ET\x00" + s[i + 1..]).b)
  puts "symentry: loaded past the limit"
rescue SystemStackError, ArgumentError => e
  puts "symentry: #{e.class}: #{e.message}"
end
# A record reached through a wrapped symbol's ivar list costs 3 units a level
# of a budget of 2*$max (a record 2, the list 1): objsym loads $objsym levels
# and refuses one more.
$objsym = %d
begin
  Marshal.load(stream(kinds["objsym"], $objsym + 1))
  puts "objsym past budget: loaded"
rescue SystemStackError => e
  puts "objsym past budget: #{e.class}: #{e.message}"
end
puts "objsym at budget: #{Marshal.load(stream(kinds["objsym"], $objsym)).class}"
# Plain records read under open lists count those lists too: n objsym levels
# then k nested arrays load while 3n + 2(k+1) <= 2*$max, far below $max records.
def mixed(n, k)
  ("\x04\b" + "oI:\x06A\x06:\x06E" * n + "[\x06" * k + "0" + "\x00" * n).b
end
n = $objsym - 1000
k = (2 * $max - 1 - 3 * n) / 2
puts "mixed at budget: #{Marshal.load(mixed(n, k)).class}"
begin
  Marshal.load(mixed(n, k + 1))
  puts "mixed past budget: loaded"
rescue SystemStackError => e
  puts "mixed past budget: #{e.class}: #{e.message}"
end
# A wrapped class name with an EMPTY ivar list reads no value after it, so no
# readBounded sees the unit it costs: the list's own entry check is what
# refuses it. n objsym levels, k arrays, then such an object: its list is
# refused when 3n + 2k + 2 >= 2*$max, while the record before it is not.
def listend(n, k)
  ("\x04\b" + "oI:\x06A\x06:\x06E" * n + "[\x06" * k + "oI:\x06A\x00\x00" + "\x00" * n).b
end
k = (2 * $max - 3 * n - 1) / 2
puts "listend below budget: #{Marshal.load(listend(n, k - 1)).class}"
begin
  Marshal.load(listend(n, k))
  puts "listend at budget: loaded"
rescue SystemStackError => e
  puts "listend at budget: #{e.class}: #{e.message}"
end
`, maxMarshalDepth, maxMarshalSymbolDepth, marshalDepthBudget/3)
	got := runAtDepth(t, defaultMaxCallDepth, src)
	want := fmt.Sprintf(`array: SystemStackError: stack level too deep
hash: SystemStackError: stack level too deep
ivar: SystemStackError: stack level too deep
extend: SystemStackError: stack level too deep
object: SystemStackError: stack level too deep
struct: SystemStackError: stack level too deep
userclass: SystemStackError: stack level too deep
usermarshal: SystemStackError: stack level too deep
data: SystemStackError: stack level too deep
ivarvalue: SystemStackError: stack level too deep
objsym: SystemStackError: stack level too deep
ivarkey: SystemStackError: stack level too deep
array at limit: depth %d
symkeys: SystemStackError: stack level too deep
symkeys at limit: :A
symentry: SystemStackError: stack level too deep
objsym past budget: SystemStackError: stack level too deep
objsym at budget: A
mixed at budget: A
mixed past budget: SystemStackError: stack level too deep
listend below budget: A
listend at budget: SystemStackError: stack level too deep`, maxMarshalDepth-1)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestMarshalLoadDepthCountsNestingNotRecords asserts that the depth counter
// is released when a record returns or raises: a wide stream of many shallow
// records, far more records than maxMarshalDepth, loads, and a load that
// raised SystemStackError leaves the next load unaffected.
func TestMarshalLoadDepthCountsNestingNotRecords(t *testing.T) {
	src := fmt.Sprintf(`$max = %d
wide = Marshal.load(Marshal.dump(Array.new($max * 2) { [[1]] }))
puts "wide: #{wide.size} #{wide.last.inspect}"
h = Marshal.load(Marshal.dump(Array.new($max * 2) { |i| {i => "x"} }))
puts "hashes: #{h.size}"
deep = ("\x04\b" + "[\x06" * $max + "0").b
begin
  Marshal.load(deep)
rescue SystemStackError
  puts "deep: raised"
end
puts "after: #{Marshal.load(Marshal.dump([[[:ok]]])).inspect}"
# One object with n sibling ivars whose names are 'I'-wrapped symbols: each
# name's list is closed before the next opens, as MRI's r_symreal loops over
# them (marshal.c:1616-1621), so n past $maxsym still loads. A list counter
# that a sibling failed to give back would refuse this flat stream.
def mlong(n)
  return (n + 5).chr if n < 123
  b = []
  while n > 0
    b << (n & 0xff)
    n >>= 8
  end
  b.size.chr + b.pack("C*")
end
class A; end
n = %d + 8000
body = +"".b
n.times do |i|
  name = "@\u00e9#{i}".b
  body << "I:".b << mlong(name.bytesize) << name << "\x06:\x06ET".b << "0".b
end
puts "siblings: #{Marshal.load(("\x04\bo:\x06A".b + mlong(n) + body).b).instance_variables.size}"
`, maxMarshalDepth, maxMarshalSymbolDepth)
	got := runAtDepth(t, defaultMaxCallDepth, src)
	want := fmt.Sprintf(`wide: %d [[1]]
hashes: %d
deep: raised
after: [[[:ok]]]
siblings: %d`, 2*maxMarshalDepth, 2*maxMarshalDepth, maxMarshalSymbolDepth+8000)
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestMarshalLoadSymbolIvarPrefixesLoop asserts that a run of 'I' prefixes
// before a symbol is consumed by a loop reading ONE ivar list, as MRI's r_symbol
// does (marshal.c:1634-1654). The recursive reader it replaces read one list
// per 'I' and died with "fatal error: stack overflow" on about 6 MB of them.
// Both answers below are MRI 4.0.10's.
func TestMarshalLoadSymbolIvarPrefixesLoop(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(marshalDepthStackLimit))
	src := `class O; attr_reader :a; end
n = 3_000_000
begin
  Marshal.load(("\x04\bo" + "I" * n + ":\x06A\x00" + "\x00" * n).b)
rescue ArgumentError => e
  puts "many I: #{e.message}"
end
puts "one list: #{Marshal.load("\x04\bo:\x06O\x06II:\x07@a\x00i\x06".b).a}"
`
	got := runAtDepth(t, defaultMaxCallDepth, src)
	want := "many I: undefined class/module A\none list: 1"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestMarshalLoadDepthSpansNestedLoads asserts that a _load which calls
// Marshal.load again continues the depth count of the load that called it.
// With a counter per reader, every nested load started again at zero, so 40
// nested loads of 65535 levels each (5.3 MB) died with "fatal error: stack
// overflow". It also asserts that a nested load whose SystemStackError is
// rescued inside _load hands the outer load back the depth it had.
func TestMarshalLoadDepthSpansNestedLoads(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(marshalDepthStackLimit))
	src := fmt.Sprintf(`$max = %d
def mlong(n)
  return (n + 5).chr if n < 123
  b = []
  while n > 0
    b << (n & 0xff)
    n >>= 8
  end
  b.size.chr + b.pack("C*")
end
class N; def self._load(s) = Marshal.load(s); end
# Each stream is k arrays around a 'u' record of N whose payload is the next
# stream; the innermost is k arrays around 0. levels(k, loads) nests
# (loads + 1) streams of k+1 records each.
def nested(k, loads)
  s = ("\x04\b" + "[\x06" * k + "0").b
  loads.times { s = ("\x04\b" + "[\x06" * k + "u:\x06N" + mlong(s.bytesize)).b + s }
  s
end
k = $max / 3 - 1000
v = Marshal.load(nested(k, 2))
puts "2 nested loads: #{v.is_a?(Array)}"
begin
  Marshal.load(nested(k, 3))
  puts "3 nested loads: loaded past the limit"
rescue SystemStackError => e
  puts "3 nested loads: #{e.class}"
end
$deep = ("\x04\b" + "[\x06" * $max + "0").b
class R
  def self._load(_)
    Marshal.load($deep)
  rescue SystemStackError
    :rescued
  end
end
# k arrays, then R (its nested load raises and is rescued), then the outer
# load goes on: it must still refuse at maxMarshalDepth, no sooner, no later.
s = ("\x04\b" + "[\x07" + "u:\x06R\x00" + "[\x06" * ($max - 2) + "0").b
v = Marshal.load(s)
puts "after rescue: #{v[0].inspect}"
begin
  Marshal.load(("\x04\b" + "[\x07" + "u:\x06R\x00" + "[\x06" * $max + "0").b)
  puts "after rescue, past the limit: loaded"
rescue SystemStackError
  puts "after rescue, past the limit: raised"
end
# The same rescue under n open wrapped-symbol lists: the nested load must hand
# back the n lists it found, not zero. n objsym levels, R as the innermost
# class name's list value, then m more objsym levels through that object's
# @a. n + m levels cost 3(n + m) units of 2*$max: 30000 + 13600 load and
# 30000 + 14000 are refused. Counting the n lists as 0 after the rescue would
# load the second too (2*44000 + 14000 units).
class A; end
def objr(n, m)
  ("\x04\b" + "oI:\x06A\x06:\x06E" * n + "u:\x06R\x00" + "\x06:\x07@a" +
   "oI:\x06A\x06:\x06E" * m + "0" + "\x00" * m + "\x00" * (n - 1)).b
end
puts "lists after rescue: #{Marshal.load(objr(30000, 13600)).class}"
begin
  Marshal.load(objr(30000, 14000))
  puts "lists after rescue, past the budget: loaded"
rescue SystemStackError
  puts "lists after rescue, past the budget: raised"
end
# The same rescue under n nested symbol keys: R is the deepest key's value,
# then an 'I'-wrapped symbol with m nested keys of its own. n + m keys count
# against $maxsym together: n = m = $maxsym/2 - 1000 load, $maxsym/2 + 8000
# are refused. Counting the n keys as 0 after the rescue would load the second.
$maxsym = %d
def keysr(n, m)
  inner = "I:\x06B\x06" + "I:\x06E\x06" * m + ":\x06E" + "T" * (m + 1)
  ("\x04\bI:\x06A\x06" + "I:\x06E\x06" * n + ":\x06E" +
   "[\x07u:\x06R\x00" + inner + "T" * n).b
end
k = $maxsym / 2 - 1000
Marshal.load(keysr(k, k))
puts "keys after rescue: loaded"
begin
  k = $maxsym / 2 + 8000
  Marshal.load(keysr(k, k))
  puts "keys after rescue, past the limit: loaded"
rescue SystemStackError
  puts "keys after rescue, past the limit: raised"
end
`, maxMarshalDepth, maxMarshalSymbolDepth)
	got := runAtDepth(t, defaultMaxCallDepth, src)
	want := `2 nested loads: true
3 nested loads: SystemStackError
after rescue: :rescued
after rescue, past the limit: raised
lists after rescue: A
lists after rescue, past the budget: raised
keys after rescue: loaded
keys after rescue, past the limit: raised`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestMaxMarshalDepthIsAboveMRI pins the constant above the deepest nested
// stream MRI 4.0.10 was measured to load (50000 nested arrays), so a stream
// that loads on MRI loads here too.
func TestMaxMarshalDepthIsAboveMRI(t *testing.T) {
	const deepestMRILoad = 50000
	if maxMarshalDepth <= deepestMRILoad {
		t.Errorf("maxMarshalDepth = %d is not above %d, the depth MRI 4.0.10 loads", maxMarshalDepth, deepestMRILoad)
	}
	// MRI 4.0.10 loads 130000 nested 'I'-wrapped symbol keys and refuses
	// 135000; symkeys(n) reads n nested symbol ivar lists, and loads up to
	// n = maxMarshalSymbolDepth (TestMarshalLoadDepthIsBounded).
	const deepestMRISymbolLoad = 130000
	if maxMarshalSymbolDepth < deepestMRISymbolLoad {
		t.Errorf("maxMarshalSymbolDepth = %d is not above %d, the symbol-key depth MRI 4.0.10 loads", maxMarshalSymbolDepth, deepestMRISymbolLoad)
	}
	// MRI 4.0.10 loads 37000 levels of objects whose 'I'-wrapped class name's
	// ivar is the next object ("oI:\x06A\x06:\x06E"*n) and refuses 38000; at 3
	// budget units a level, rbgo loads marshalDepthBudget/3 of them
	// (TestMarshalLoadDepthIsBounded).
	const deepestMRIObjSymLoad = 37000
	if marshalDepthBudget/3 <= deepestMRIObjSymLoad {
		t.Errorf("marshalDepthBudget/3 = %d is not above %d, the objsym depth MRI 4.0.10 loads", marshalDepthBudget/3, deepestMRIObjSymLoad)
	}
}
