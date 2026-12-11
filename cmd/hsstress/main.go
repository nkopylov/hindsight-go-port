// Command hsstress is the mixed-fleet stress of gate G4.8 (plan phase 4, P4.31): one database, Go and
// Python workers claiming from it side by side, about a thousand mixed tasks, kill -9 of a random fleet
// member every 10-30 s with a restart under the same id, embeddings faults in the first 60% of the run,
// I1-I5 sampled every 100 ms, the status-transition log and an execution log on both sides.
//
//	hsstress run --go-workers 3 --py-workers 1 --tasks 1000 --kills 10 --seed 1 --out out/stress/mix-1
//	hsstress run --go-workers 0 --py-workers 4 --tasks 1000 --kills 10 --seed 1 --out out/stress/py-1
//	hsstress run --hybrid --tasks 1000 --kills 10 --seed 1 --out out/stress/hy-1
//	hsstress verify out/stress
//	hsstress handover --out out/stress-handover
//	hsstress handover8 --go-bin BIN --out out/p62/handover8      (plan phase 6 P6.2, H1-H8)
//	hsstress repro-selflink --side python|go --out out/stress-repro
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hsstress run|verify|handover|handover8|repro-selflink ...")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	case "handover":
		err = cmdHandover(os.Args[2:])
	case "handover8":
		err = cmdHandover8(os.Args[2:])
	case "repro-selflink":
		err = cmdRepro(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "hsstress: %v\n", err)
		os.Exit(1)
	}
}
