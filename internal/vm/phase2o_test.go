package vm_test

import "testing"

func TestTopLevelIvars(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"set_get", "@x = 5\np @x", "5\n"},
		{"undefined_nil", `p @nope`, "nil\n"},
		{"op_assign", "@x = 5\n@x += 3\np @x", "8\n"},
		{"or_assign_fresh", "@y ||= 10\np @y", "10\n"},
		{"or_assign_keeps", "@y = 1\n@y ||= 99\np @y", "1\n"},
		{"self_is_main", `puts self`, "main\n"},
		// top-level methods run with self = main, so they share its ivars
		{
			"shared_with_method",
			"@n = 0\ndef inc\n  @n += 1\nend\ninc\ninc\np @n",
			"2\n",
		},
		{
			"shared_array",
			"@items = []\ndef add(x)\n  @items << x\nend\nadd(1)\nadd(2)\np @items",
			"[1, 2]\n",
		},
		// value types still cannot hold ivars (no-op set, nil get)
		{
			"value_type_no_ivar",
			// An Integer is frozen, so vm_setivar_slowpath's rb_check_frozen
			// refuses `@v = 1` on it: ruby 4.0.5 prints the FrozenError below
			// (checked with the oracle, 2026-12-13); the old expectation "nil"
			// recorded rbgo silently dropping the assignment.
			"class Integer\n  def stash\n    @v = 1\n    @v\n  end\nend\nbegin; p 5.stash; rescue => e; p [e.class, e.message]; end",
			"[FrozenError, \"can't modify frozen Integer: 5\"]\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := eval(t, tc.src); got != tc.want {
				t.Errorf("src=%q got=%q want=%q", tc.src, got, tc.want)
			}
		})
	}
}
