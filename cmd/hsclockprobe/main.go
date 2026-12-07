// Command hsclockprobe prints the harness clock as the Go server will see it (stand-in for the Go
// server in gate H1 until one exists): clock.File.Now() in RFC 3339, UTC.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

func main() {
	path := flag.String("file", os.Getenv(clock.EnvFile), "clock file (default $"+clock.EnvFile+")")
	flag.Parse()
	if *path == "" {
		fmt.Fprintln(os.Stderr, "hsclockprobe: no clock file (--file or $"+clock.EnvFile+")")
		os.Exit(2)
	}
	c, err := clock.NewFile(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hsclockprobe:", err)
		os.Exit(1)
	}
	fmt.Println(c.Now().Format(time.RFC3339Nano))
}
