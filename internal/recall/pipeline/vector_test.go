package pipeline

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

func TestParseVectorIsThatOfJSON(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	texts := []string{"[]", "", "[", "]", "null", "[1,]", "[1,x]", "1,2", "1,2]", "[1,2", "[1e99]", "[-0,1e-45,3.4028235e+38]", "[1, 2]", "[[1]]", "[1e]"}
	for range 200 {
		var l []string
		for range 1 + rnd.IntN(40) {
			l = append(l, fmt.Sprint(math.Float32frombits(rnd.Uint32()&^(1<<30))))
		}
		texts = append(texts, "["+strings.Join(l, ",")+"]")
	}
	for _, text := range texts {
		var want []float32
		wantErr := json.Unmarshal([]byte(text), &want)
		got, err := parseVector(text)
		if fmt.Sprint(err) != fmt.Sprint(wantErr) || err == nil && !reflect.DeepEqual(got, want) {
			t.Errorf("%.60s: %v, %v, want %v, %v", text, got, err, want, wantErr)
		}
	}
}
