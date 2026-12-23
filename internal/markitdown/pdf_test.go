package markitdown

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/klippa-app/go-pdfium"

	hsclock "github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pdfpool"
)

// onePage is a PDF whose only page has the content, compressed.
func onePage(t *testing.T, content func(write func(string))) []byte {
	t.Helper()
	var stream bytes.Buffer
	z := zlib.NewWriter(&stream)
	content(func(s string) {
		if _, err := z.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	})
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 600 800] /Contents 5 0 R /Resources << /Font << /F 4 0 R >> >> >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", stream.Len(), stream.String()),
	}
	var out, table bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	for i, o := range objects {
		fmt.Fprintf(&table, "%010d 00000 n \n", out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	at := out.Len()
	fmt.Fprintf(&out, "xref\n0 6\n0000000000 65535 f \n%strailer << /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF", table.String(), at)
	return out.Bytes()
}

func TestPDFGapsPartWords(t *testing.T) {
	data := onePage(t, func(write func(string)) {
		write("BT /F 10 Tf ")
		for row := range 4 {
			for col, s := range []string{"[(two) -250 (words)] TJ", "(b) Tj", "(c) Tj"} {
				write(fmt.Sprintf("1 0 0 1 %d %d Tm %s ", 50+150*col, 700-20*row, s))
			}
		}
		write("ET")
	})
	got, err := Convert(context.Background(), data, "a.pdf", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "| two words | b   | c   |"; !strings.HasPrefix(got, want) {
		t.Errorf("got\n%s\nwant it to start with %s", got, want)
	}
}

func TestPDFBombs(t *testing.T) {
	for name, content := range map[string]func(write func(string)){
		"spaces": func(write func(string)) {
			for range 1000 {
				write(strings.Repeat(" ", 1<<20))
			}
		},
		"states": func(write func(string)) {
			for range 20 {
				write(strings.Repeat("q ", 1<<20))
			}
		},
		"letters": func(write func(string)) {
			write("BT /F 12 Tf " + strings.Repeat("(abcdefghij) Tj ", 11_000) + "ET")
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Convert(context.Background(), onePage(t, content), "a.pdf", Options{})
			if err == nil {
				t.Fatalf("converted to %d bytes", len(got))
			}
			if !strings.Contains(err.Error(), "limit") && !strings.Contains(err.Error(), "too much memory") {
				t.Error(err)
			}
		})
	}
}

func TestPDFScatteredText(t *testing.T) {
	const n = 60_000
	got, err := Convert(context.Background(), onePage(t, func(write func(string)) {
		write("BT /F 6 Tf ")
		for i := range n {
			write(fmt.Sprintf("1 0 0 1 %d %d Tm (x) Tj ", i*37%590, i*91%790))
		}
		write("ET")
	}), "a.pdf", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if c := strings.Count(got, "x"); c < n*9/10 {
		t.Errorf("%d letters of %d", c, n)
	}
}

func TestPDFStopsAtTheDeadline(t *testing.T) {
	if err := pdfpool.Run(context.Background(), time.Minute, func(pdfium.Pdfium) error { return nil }); err != nil {
		t.Fatal(err)
	}
	data := onePage(t, func(write func(string)) {
		write("BT /F 12 Tf " + strings.Repeat("(abcdefghij) Tj ", 100_000) + "ET")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := hsclock.MonoNow()
	if _, err := Convert(ctx, data, "a.pdf", Options{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if took := hsclock.Since(start); took > 5*time.Second {
		t.Errorf("stopped after %s", took)
	}
	if _, err := Convert(context.Background(), onePage(t, func(write func(string)) { write("BT /F 12 Tf 50 50 Td (next) Tj ET") }), "b.pdf", Options{}); err != nil {
		t.Errorf("the file after it: %v", err)
	}
}
