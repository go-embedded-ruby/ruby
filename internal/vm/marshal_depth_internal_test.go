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
# Each kind is [prefix of the first level, prefix of every later level, tail].
# A stream of n levels holds n nesting records, then the tail: n+1 records
# read by nested readObject calls.
kinds = {
  "array"  => ["[\x06", "[\x06", "0"],
  "hash"   => ["{\x06i\x00", "{\x06i\x00", "0"],
  "ivar"   => ["I", "I", "0"],
  "extend" => ["e:\x06M", "e;\x00", "0"],
}
def stream(kind, n)
  first, rest, tail = kind
  tail += "\x00" * n if first == "I"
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
`, maxMarshalDepth)
	got := runAtDepth(t, defaultMaxCallDepth, src)
	want := fmt.Sprintf(`array: SystemStackError: stack level too deep
hash: SystemStackError: stack level too deep
ivar: SystemStackError: stack level too deep
extend: SystemStackError: stack level too deep
array at limit: depth %d`, maxMarshalDepth-1)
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
`, maxMarshalDepth)
	got := runAtDepth(t, defaultMaxCallDepth, src)
	want := fmt.Sprintf(`wide: %d [[1]]
hashes: %d
deep: raised
after: [[[:ok]]]`, 2*maxMarshalDepth, 2*maxMarshalDepth)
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
}
