// Command loadgen writes log lines to stdout and stderr for the E2E tests.
//
//	-mode json|logfmt|raw   -count N lines, as fast as possible (or -rate lines/s)
//	-mode mixed             -count N rounds of loadgen.MixedRecords records covering every feature
//
// It prints nothing else: any extra line would be one more log record.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/d1agnoze/docker-ld-otpl/internal/loadgen"
)

func main() {
	mode := flag.String("mode", "json", "json, logfmt, raw or mixed")
	count := flag.Int("count", 1000, "lines (or rounds for mixed)")
	rate := flag.Int("rate", 0, "lines per second, 0 for as fast as possible")
	flag.Parse()
	if err := loadgen.Write(os.Stdout, os.Stderr, *mode, *count, *rate); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
