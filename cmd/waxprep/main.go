// Command waxprep is the WaxPrep application entry point.
//
// This temporary command provides a testable smoke path until Stage 03 adds
// real startup and operational behavior.
package main

import "os"

func main() {
	os.Exit(run())
}

func run() int {
	return 0
}
