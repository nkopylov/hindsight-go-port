// Command fakego stands in for the Go server in hsrun's tests: it reads the profile env, pings its
// database and answers /health with the harness clock in the Date header (FAKEGO_REAL_DATE=1 keeps
// the real one, which hsrun must refuse).
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

func main() {
	c, err := clock.FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx := context.Background()
	db, err := pgx.Connect(ctx, os.Getenv("HINDSIGHT_API_DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var dbNow time.Time
	if err := db.QueryRow(ctx, "SELECT now()").Scan(&dbNow); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	realDate := os.Getenv("FAKEGO_REAL_DATE") == "1"
	http.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if !realDate {
			w.Header().Set("Date", c.Now().UTC().Format(http.TimeFormat))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"healthy","db_started":%q}`, dbNow.UTC().Format(time.RFC3339))
	})
	addr := os.Getenv("HINDSIGHT_API_HOST") + ":" + os.Getenv("HINDSIGHT_API_PORT")
	if err := http.ListenAndServe(addr, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
