package dburl

import (
	"reflect"
	"testing"
)

func TestToLibpqURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "",
		"pg0":                        "pg0",
		"pg0://hs:5432":              "pg0://hs:5432",
		"postgresql://u:p@h:5432/db": "postgresql://u:p@h:5432/db",
		"postgresql+asyncpg://u:p@h/db?ssl=require":        "postgresql://u:p@h/db?sslmode=require",
		"postgres://u@h/db":                                "postgresql://u@h/db",
		"POSTGRES+ASYNCPG://u@h/db?a=1&ssl=&b":             "postgresql://u@h/db?a=1&sslmode=&b=",
		"postgresql://u@h/db?options=-c%20search_path%3Dx": "postgresql://u@h/db?options=-c+search_path%3Dx",
		"postgresql://u@h/db?application_name=a+b":         "postgresql://u@h/db?application_name=a+b",
		"mysql://u@h/db?ssl=1":                             "mysql://u@h/db?ssl=1",
		"postgresql:///db?ssl=1":                           "postgresql:/db?sslmode=1",
		"postgresql://u@h/db?x=%C3%A9#frag":                "postgresql://u@h/db?x=%C3%A9#frag",
		"postgresql://u@h/db?x=%E2%82":                     "postgresql://u@h/db?x=%EF%BF%BD",
	} {
		got, err := ToLibpqURL(in)
		if err != nil || got != want {
			t.Errorf("ToLibpqURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"postgresql://u@[::1/db", "postgresql://u@[1.2.3.4]/db", "postgresql://u@[vz]/db"} {
		if _, err := ToLibpqURL(bad); err == nil {
			t.Errorf("ToLibpqURL(%q): no error", bad)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestParsePg0URL(t *testing.T) {
	for in, want := range map[string]Pg0URL{
		"pg0":                        {IsPg0: true, Instance: "hindsight"},
		"pg0?max_connections=300&a=": {IsPg0: true, Instance: "hindsight", Config: [][2]string{{"max_connections", "300"}}},
		"pg0://hs-go-test:55499":     {IsPg0: true, Instance: "hs-go-test", Port: ptr(55499)},
		"pg0://name":                 {IsPg0: true, Instance: "name"},
		"pg0://":                     {IsPg0: true, Instance: "hindsight"},
		"pg0://u:p@w@n:1?a=1&b=2&a=3": {IsPg0: true, Instance: "n", Port: ptr(1), Username: ptr("u"), Password: ptr("p@w"),
			Config: [][2]string{{"a", "3"}, {"b", "2"}}},
		"pg0://u:@n":       {IsPg0: true, Instance: "n", Username: ptr("u"), Password: ptr("")},
		"pg0://:pw@n":      {IsPg0: true, Instance: "n", Password: ptr("pw")},
		"postgresql://x/y": {},
		"pg0x":             {},
	} {
		got, err := ParsePg0URL(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParsePg0URL(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	if _, err := ParsePg0URL("pg0://n:x"); err == nil || err.Error() != "invalid literal for int() with base 10: 'x'" {
		t.Errorf("bad port: %v", err)
	}
}

func TestApplicationName(t *testing.T) {
	for in, want := range map[string]string{
		"postgresql://h/db":                                           "",
		"postgresql://h/db?application_name=hs":                       "hs",
		"postgresql://h/db?application_name=a&application_name=":      "a",
		"postgresql://h/db?application_name=a&application_name=b%20c": "b c",
	} {
		if got := ApplicationName(in); got != want {
			t.Errorf("ApplicationName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestToLibpqURLBrackets(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://u:p@[::1]:5432/db": "postgresql://u:p@[::1]:5432/db",
		"postgres:////var/run":         "postgresql:////var/run",
	} {
		if got, err := ToLibpqURL(in); err != nil || got != want {
			t.Errorf("ToLibpqURL(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"postgres://h[::1]/db", "postgres://[::1]x/db", "postgres://[::1]@h/db"} {
		if got, err := ToLibpqURL(in); err == nil {
			t.Errorf("ToLibpqURL(%q) = %q, want an error", in, got)
		}
	}
}
