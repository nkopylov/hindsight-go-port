package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"unicode/utf8"

	"github.com/tiktoken-go/tokenizer"
)

func trunc(enc tokenizer.Codec, s string, n int) (string, int) {
	ids, _, _ := enc.Encode(s)
	if len(ids) <= n {
		return s, len(ids)
	}
	out, _ := enc.Decode(ids[:n])
	b := []byte(out)
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b), len(ids)
}

func main() {
	o, _ := tokenizer.Get(tokenizer.O200kBase)
	c, _ := tokenizer.Get(tokenizer.Cl100kBase)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	for sc.Scan() {
		var s string
		json.Unmarshal(sc.Bytes(), &s)
		oi, _, _ := o.Encode(s)
		ci, _, _ := c.Encode(s)
		t5, _ := trunc(o, s, 5)
		r, _ := json.Marshal([]any{len(oi), len(ci), t5})
		fmt.Fprintln(w, string(r))
	}
}
