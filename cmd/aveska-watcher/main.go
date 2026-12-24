// Command aveska-watcher receives heartbeats, checks URLs and sends alerts.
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
		v := buildinfo.WatcherVersion{V: buildinfo.ContractVersion, Watcher: buildinfo.Version}
		if err := buildinfo.WriteJSON(stdout, v); err != nil {
			return 1
		}
		return 0
	}
	fmt.Fprintln(stderr, "pemakaian: aveska-watcher version")
	return 2
}
