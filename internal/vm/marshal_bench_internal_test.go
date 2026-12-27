package vm

import (
	"bytes"
	"testing"

	"github.com/go-embedded-ruby/ruby/internal/compiler"
	"github.com/go-ruby-parser/parser"
)

// BenchmarkMarshalLoad decodes a stream of 20000 small records of each common
// kind (arrays, strings with an encoding ivar, symbol-keyed hashes, floats),
// the shape of a typical Marshal cache entry. It measures the per-record cost
// of readObject, which is where the depth bound is paid.
func BenchmarkMarshalLoad(b *testing.B) {
	prog, err := parser.Parse(`Array.new(20000) { |i| [i, "s#{i}", {k: i.to_f}] }`)
	if err != nil {
		b.Fatal(err)
	}
	iseq, err := compiler.Compile(prog)
	if err != nil {
		b.Fatal(err)
	}
	vm := New(&bytes.Buffer{})
	v, err := vm.Run(iseq)
	if err != nil {
		b.Fatal(err)
	}
	data := vm.marshalDump(v, -1)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		vm.marshalLoad(data, nil, false)
	}
}
