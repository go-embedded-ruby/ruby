package vm

import "testing"

// JSON::VERSION is the json gem bundled with the Ruby release rbgo reports:
// MRI 4.0.10 prints "2.18.3" (ext/json/lib/json/version.rb at v4.0.10), and
// the constant is a frozen String.
func TestJSONVersion(t *testing.T) {
	src := `require "json"
p JSON::VERSION, JSON::VERSION.frozen?, JSON::VERSION.class`
	want := "\"2.18.3\"\ntrue\nString"
	if got := runSrc(t, src); got != want {
		t.Errorf("JSON::VERSION probe => %q, want %q", got, want)
	}
}
