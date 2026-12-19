package args

import (
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

// Ports of the helper classes of tests/test_mcp_tools.py: TestParseTimestamp, TestBuildContentDict
// and TestValidateMentalModelInputs.

var jan15 = pyiso.DateTime{Year: 2024, Month: 1, Day: 15, Hour: 10, Minute: 30}

func utc(d pyiso.DateTime) pyiso.DateTime {
	d.Aware = true
	return d
}

func TestPortedParseTimestamp(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     pyiso.DateTime
	}{
		{"test_parse_iso_format_with_z", "2024-01-15T10:30:00Z", utc(jan15)},
		{"test_parse_iso_format_with_offset", "2024-01-15T10:30:00+00:00", utc(jan15)},
		{"test_parse_iso_format_without_tz", "2024-01-15T10:30:00", jan15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTimestamp(tc.in)
			if err != nil || got != tc.want {
				t.Errorf("ParseTimestamp(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
			}
		})
	}
	t.Run("test_parse_invalid_format_raises", func(t *testing.T) {
		_, err := ParseTimestamp("not-a-date")
		if _, ok := err.(*pyiso.Error); !ok || !strings.Contains(err.Error(), "Invalid timestamp format") {
			t.Errorf("err %v", err)
		}
	})
}

func TestPortedBuildContentDict(t *testing.T) {
	ptr := func(s string) *string { return &s }
	build := func(content string, ts *string) (ContentDict, string) {
		return BuildContentDict(content, "test_context", ts, nil, nil, nil, nil, nil, nil)
	}
	t.Run("test_basic_content", func(t *testing.T) {
		d, msg := build("test content", nil)
		if msg != "" || d.Content != "test content" || d.Context != "test_context" || d.EventDate != nil {
			t.Errorf("%+v %q", d, msg)
		}
	})
	t.Run("test_with_valid_timestamp", func(t *testing.T) {
		d, msg := build("test content", ptr("2024-01-15T10:30:00Z"))
		if msg != "" || d.Content != "test content" || d.Context != "test_context" || d.EventDate == nil || *d.EventDate != utc(jan15) {
			t.Errorf("%+v %q", d, msg)
		}
	})
	t.Run("test_with_invalid_timestamp", func(t *testing.T) {
		d, msg := build("test content", ptr("invalid"))
		if !strings.Contains(msg, "Invalid timestamp format") || !reflect.DeepEqual(d, ContentDict{}) {
			t.Errorf("%+v %q", d, msg)
		}
	})
	t.Run("test_with_none_timestamp", func(t *testing.T) {
		if d, msg := build("test content", nil); msg != "" || d.EventDate != nil {
			t.Errorf("%+v %q", d, msg)
		}
	})
	for _, content := range []string{"", "   ", "\n\t"} {
		t.Run("test_rejects_empty_content", func(t *testing.T) {
			if d, msg := build(content, nil); msg != "content cannot be empty" || !reflect.DeepEqual(d, ContentDict{}) {
				t.Errorf("%q: %+v %q", content, d, msg)
			}
		})
	}
}

func TestPortedValidateMentalModelInputs(t *testing.T) {
	s := func(v string) *string { return &v }
	n := func(v int) *int { return &v }
	for _, tc := range []struct {
		name              string
		nameIn, sourceIn  *string
		maxTokens         *int
		want, wantContain string
	}{
		{name: "test_valid_inputs", nameIn: s("Test"), sourceIn: s("query"), maxTokens: n(2048)},
		{name: "test_none_inputs"},
		{name: "test_empty_name", nameIn: s(""), want: "name cannot be empty"},
		{name: "test_whitespace_name", nameIn: s("   "), want: "name cannot be empty"},
		{name: "test_empty_source_query", sourceIn: s(""), want: "source_query cannot be empty"},
		{name: "test_whitespace_source_query", sourceIn: s("  \t  "), want: "source_query cannot be empty"},
		{name: "test_max_tokens_too_low", maxTokens: n(0), wantContain: "max_tokens must be between 256 and 8192"},
		{name: "test_max_tokens_too_high", maxTokens: n(10000), wantContain: "max_tokens must be between 256 and 8192"},
		{name: "test_max_tokens_at_lower_bound", maxTokens: n(256)},
		{name: "test_max_tokens_at_upper_bound", maxTokens: n(8192)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateMentalModelInputs(tc.nameIn, tc.sourceIn, tc.maxTokens, nil)
			switch {
			case tc.wantContain != "":
				if !strings.Contains(got, tc.wantContain) {
					t.Errorf("got %q, want it to contain %q", got, tc.wantContain)
				}
			case got != tc.want:
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
