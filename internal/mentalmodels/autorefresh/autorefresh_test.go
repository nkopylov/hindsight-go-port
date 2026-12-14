package autorefresh

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
)

func TestPyList(t *testing.T) {
	if got, want := pyList([]string{"team:a", "it's"}), `['team:a', "it's"]`; got != want {
		t.Fatalf("pyList = %s, want %s", got, want)
	}
}

func TestSummaryLineOutsideAJobIsDropped(t *testing.T) {
	consolidation.SummaryLine(context.Background(), "[5] ignored")
}
