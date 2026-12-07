package temporal

import (
	_ "embed"
	"encoding/json"
	"strconv"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

//go:generate ../../.venv-ref/bin/python -I ../../tools/temporalcorpus/locales.py

//go:embed dateparser_data.json
var dataJSON []byte

type localeData struct {
	Name                   string          `json:"name"`
	Wordchars              []string        `json:"wordchars"`
	Simplifications        [][2]string     `json:"simplifications"`
	SentenceSplitter       string          `json:"sentence_splitter"`
	SortedWords            []string        `json:"sorted_words"`
	SplitDictionary        map[string]bool `json:"split_dictionary"`
	WeekdayModifierEntries []string        `json:"weekday_modifier_entries"`
}

type tzZone struct {
	Name   string
	Offset int
}

func (z *tzZone) UnmarshalJSON(b []byte) error {
	var v [2]json.RawMessage
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if err := json.Unmarshal(v[0], &z.Name); err != nil {
		return err
	}
	return json.Unmarshal(v[1], &z.Offset)
}

var data = func() (d struct {
	Locales   map[string]localeData `json:"locales"`
	Timezones struct {
		Reverse struct {
			Pattern string   `json:"pattern"`
			Zones   []tzZone `json:"zones"`
		} `json:"reverse"`
		Words struct {
			Zones []tzZone `json:"zones"`
		} `json:"words"`
	} `json:"timezones"`
	Classes map[string][][2]rune `json:"classes"`
},
) {
	if err := json.Unmarshal(dataJSON, &d); err != nil {
		panic(err)
	}
	return d
}()

func rangeTable(name string) *unicode.RangeTable {
	t := &unicode.RangeTable{}
	for _, r := range data.Classes[name] {
		if r[1] <= 0xFFFF {
			t.R16 = append(t.R16, unicode.Range16{Lo: uint16(r[0]), Hi: uint16(r[1]), Stride: 1})
			continue
		}
		if r[0] <= 0xFFFF {
			t.R16 = append(t.R16, unicode.Range16{Lo: uint16(r[0]), Hi: 0xFFFF, Stride: 1})
			r[0] = 0x10000
		}
		t.R32 = append(t.R32, unicode.Range32{Lo: uint32(r[0]), Hi: uint32(r[1]), Stride: 1})
	}
	return t
}

var (
	rxWordTable  = rangeTable("rx_word")
	rxDigitTable = rangeTable("rx_digit")
	rxSpaceTable = rangeTable("rx_space")
	pyDigitTable = rangeTable("py_isdigit")
	naive        = pyfmt.Naive
)

func rxWord(r rune) bool  { return unicode.Is(rxWordTable, r) }
func rxDigit(r rune) bool { return unicode.Is(rxDigitTable, r) }
func rxSpace(r rune) bool { return unicode.Is(rxSpaceTable, r) }

func pyIsDigit(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.Is(pyDigitTable, r) {
			return false
		}
	}
	return true
}

func digitValue(r rune) int {
	n := 0
	for pyre.IsDigit(r - rune(n+1)) {
		n++
	}
	return n % 10
}

func decimalValue(s string) int {
	v := 0
	for _, r := range s {
		v = v*10 + digitValue(r)
	}
	return v
}

func itoa(n int) string { return strconv.Itoa(n) }
