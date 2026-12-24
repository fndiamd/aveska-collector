// Command aveska is the collector that runs on every monitored VPS.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		v := buildinfo.CollectorVersion{V: buildinfo.ContractVersion, Collector: buildinfo.Version}
		if err := buildinfo.WriteJSON(stdout, v); err != nil {
			return 1
		}
		return 0
	}
	fmt.Fprintln(stderr, "pemakaian: aveska version")
	return 2
}
