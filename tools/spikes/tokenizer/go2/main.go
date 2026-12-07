package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"unicode/utf8"

	"github.com/pkoukk/tiktoken-go"
	tiktoken_loader "github.com/pkoukk/tiktoken-go-loader"
)

func trunc(enc *tiktoken.Tiktoken, s string, n int) string {
	ids := enc.EncodeOrdinary(s)
	if len(ids) <= n {
		return s
	}
	b := []byte(enc.Decode(ids[:n]))
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}

func main() {
	tiktoken.SetBpeLoader(tiktoken_loader.NewOfflineLoader())
	o, err := tiktoken.GetEncoding("o200k_base")
	if err != nil {
		panic(err)
	}
	c, err := tiktoken.GetEncoding("cl100k_base")
	if err != nil {
		panic(err)
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	for sc.Scan() {
		var s string
		json.Unmarshal(sc.Bytes(), &s)
		r, _ := json.Marshal([]any{len(o.EncodeOrdinary(s)), len(c.EncodeOrdinary(s)), trunc(o, s, 5)})
		fmt.Fprintln(w, string(r))
	}
}
