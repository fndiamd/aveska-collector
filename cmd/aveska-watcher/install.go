package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/fndiamd/aveska-collector/internal/install"
)

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	domain := fs.String("domain", "", "subdomain watcher, misalnya watcher.example.com")
	dryRun := fs.Bool("dry-run", false, "tampilkan rencana tanpa mengubah apa pun")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *domain == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	h, err := install.System(os.Stdin, stdout)
	if err != nil {
		return fail(stderr, err)
	}
	if err := h.WatcherInstall(context.Background(), *domain, *dryRun); err != nil {
		return fail(stderr, err)
	}
	return 0
}
