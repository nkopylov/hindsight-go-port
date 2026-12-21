// Command hsload measures the Go server's memory under Hermes-shaped load in the dogfood hybrid
// (plan phase 6 P6.1, gate G6.4): Postgres, the in-process hsfakellm (chat and devstub embeddings),
// Python 1.3.0 and hsfront on the host, the Go server alone in a Linux container (its /proc and its
// cgroup are what MemoryMax limits). Every suite starts the servers afresh on the same database and
// samples the Go process every --interval into <out>/<suite>.csv.
//
//	hsload --suite all|idle,recall,retain,soak --out DIR [--bank family10|locomo10 | --restore DUMP] [flags]
//	hsload compare [--quick] [flags]        Hindsight (Python) against the Go port: docs/benchmarks.md
//	hsload compare-tables RAW.json [DOC.md]  its tables again, or into the document
//	hsload check [--suites ...] [--min-idle 30m] [--min-recall 30m] [--min-soak 6h] [--soak-window 4h] DIR
package main

import (
	"fmt"
	"os"
)

func main() {
	var err error
	cmd, args := "", os.Args[1:]
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "check":
		err = checkCmd(args[1:])
	case "compare":
		err = compareCmd(args[1:])
	case "compare-tables":
		err = compareTablesCmd(args[1:])
	case "agent":
		err = agentCmd()
	case "launch":
		err = launchCmd(args[1:])
	case "relay":
		err = relayCmd()
	case "stub":
		err = stubCmd()
	default:
		err = runCmd(args)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
