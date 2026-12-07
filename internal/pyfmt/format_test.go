package pyfmt

import (
	"errors"
	"math"
	"math/big"
	"testing"
)

func TestFormatGoldens(t *testing.T) {
	cases := []struct {
		tmpl   string
		args   []any
		kwargs map[string]any
		want   string
	}{
		{"{0!r:>10}", []any{"é"}, nil, "       'é'"},
		{"{name}: {0:,d} {1:.3f} {1:%}", []any{1234567, 2.5}, map[string]any{"name": "Ёж"}, "Ёж: 1,234,567 2.500 250.000000%"},
		{"{{x}} {}", []any{"😀"}, nil, "{x} 😀"},
		{"{:_<8}|{:^9}|{:*>+7.2e}", []any{"ab", "mid", -12345.678}, nil, "ab______|   mid   |-1.23e+04"},
		{"{0:#x} {0:#o} {0:#b} {0:X} {0:c}", []any{255}, nil, "0xff 0o377 0b11111111 FF ÿ"},
		{"{:08.3f} {:+08d} {:=+10,}", []any{-3.14159, 42, 1234567}, nil, "-003.142 +0000042 +1,234,567"},
		{"{:g} {:g} {:g} {:.3}", []any{1e-5, 123456789.0, 0.0001, 1.0}, nil, "1e-05 1.23457e+08 0.0001 1.0"},
		{"{} {} {}", []any{1e16, 1e15, math.Copysign(0, -1)}, nil, "1e+16 1000000000000000.0 -0.0"},
		{"{:z.1f} {:n}", []any{-0.04, 1234}, nil, "0.0 1234"},
		{"{0[1]}{0[0]}", []any{"ab"}, nil, "ba"},
		{"{0!a} {0!s}", []any{[]any{"é", nil, true}}, nil, `['\xe9', None, True] ['é', None, True]`},
		{"{0:_x} {0:#_b}", []any{big.NewInt(1 << 40), 100}, nil, "100_0000_0000 0b1_0000_0000_0000_0000_0000_0000_0000_0000_0000_0000"},
		{"{0:010}", []any{math.Inf(1)}, nil, "0000000inf"},
		{"{0!r}", []any{Namespace{{"b", 1}, {"a", "x"}}}, nil, "namespace(b=1, a='x')"},
		{"{0.a[k]}", []any{Namespace{{"a", Dict{{"k", 7}}}}}, nil, "7"},
		{"{٣}", []any{0, 1, 2, "three"}, nil, "three"},
	}
	for _, c := range cases {
		got, err := Format(c.tmpl, c.args, c.kwargs)
		if err != nil || got != c.want {
			t.Errorf("Format(%q) = %q, %v; want %q", c.tmpl, got, err, c.want)
		}
	}
}

func TestFormatErrors(t *testing.T) {
	cases := []struct {
		tmpl       string
		args       []any
		kwargs     map[string]any
		class, msg string
	}{
		{"{a[k]} {a[0]}", nil, map[string]any{"a": Dict{{"k", 1}, {"0", 2}}}, "KeyError", "0"},
		{"x}", nil, nil, "ValueError", "Single '}' encountered in format string"},
		{"x{", nil, nil, "ValueError", "Single '{' encountered in format string"},
		{"{0:d}", []any{"s"}, nil, "ValueError", "Unknown format code 'd' for object of type 'str'"},
		{"{0:x}", []any{nil}, nil, "TypeError", "unsupported format string passed to NoneType.__format__"},
		{"{0:,é}", []any{1}, nil, "ValueError", `Cannot specify ',' with '\xe9'.`},
		{"{0!я}", []any{1}, nil, "ValueError", `Unknown conversion specifier \x44f`},
		{"{0:c}", []any{0x110000}, nil, "OverflowError", "%c arg not in range(0x110000)"},
		{"{0:e}", []any{new(big.Int).Lsh(big.NewInt(1), 1100)}, nil, "OverflowError", "int too large to convert to float"},
		{"{0:{1:{2}}}", []any{"x", 1, 2}, nil, "ValueError", "Max string recursion exceeded"},
		{"{0:.2147483648f}", []any{1.0}, nil, "ValueError", "precision too big"},
		{"{}{0}", []any{1}, nil, "ValueError", "cannot switch from automatic field numbering to manual field specification"},
		{"{5}", []any{1}, nil, "IndexError", "Replacement index 5 out of range for positional args tuple"},
		{"{0.x}", []any{"s"}, nil, "AttributeError", "'str' object has no attribute 'x'"},
		{"{0[x]}", []any{[]any{1}}, nil, "TypeError", "list indices must be integers or slices, not str"},
		{"{don't}", nil, nil, "KeyError", `"don't"`},
	}
	for _, c := range cases {
		_, err := Format(c.tmpl, c.args, c.kwargs)
		var pe *Error
		if !errors.As(err, &pe) || pe.Class != c.class || pe.Msg != c.msg {
			t.Errorf("Format(%q) error = %v; want %s: %s", c.tmpl, err, c.class, c.msg)
		}
	}
}

func TestFormatLimits(t *testing.T) {
	_, err := Format("{0:300000000}", []any{"s"}, nil)
	var pe *Error
	if !errors.As(err, &pe) || pe.Class != "MemoryError" {
		t.Errorf("huge width: err = %v, want MemoryError", err)
	}
	if got, err := Format("{0:c}", []any{0xd800}, nil); err != nil || got != "�" {
		t.Errorf("surrogate: %q, %v", got, err)
	}
}

func TestFormatUnsupportedAttribute(t *testing.T) {
	if _, err := Format("{0.upper}", []any{"s"}, nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("str.upper: err = %v, want ErrUnsupported", err)
	}
	if _, err := Format("{0}", []any{struct{}{}}, nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("struct value: err = %v, want ErrUnsupported", err)
	}
}
