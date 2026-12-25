package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/install"
)

// newHost is replaced in tests.
var newHost = func(stdout io.Writer) (*install.Host, error) {
	return install.System(os.Stdin, stdout)
}

// parseMixed parses flags that may appear before or after positional
// arguments, such as: key add "ssh-ed25519 ..." --dry-run.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func adminContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "aveska:", err)
	return 1
}

func runInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	key := fs.String("key", "", "public key HP, contoh \"ssh-ed25519 AAAA... hp-saya\"")
	services := fs.String("services", "", "service systemd yang dipantau, pisahkan dengan koma; kosongkan dengan --services=\"\"")
	dryRun := fs.Bool("dry-run", false, "tampilkan rencana tanpa mengubah apa pun")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) != 0 {
		return 2
	}
	o := install.InstallOptions{Key: *key, DryRun: *dryRun}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "services" {
			o.ServicesSet = true
		}
	})
	if o.ServicesSet {
		o.Services = splitList(*services)
	}
	h, err := newHost(stdout)
	if err != nil {
		return fail(stderr, err)
	}
	ctx, stop := adminContext()
	defer stop()
	if err := h.Install(ctx, o); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func splitList(s string) []string {
	out := []string{}
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func runUninstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	purge := fs.Bool("purge", false, "hapus juga key, konfigurasi, dan data")
	dryRun := fs.Bool("dry-run", false, "tampilkan rencana tanpa mengubah apa pun")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) != 0 {
		return 2
	}
	h, err := newHost(stdout)
	if err != nil {
		return fail(stderr, err)
	}
	ctx, stop := adminContext()
	defer stop()
	if err := h.Uninstall(ctx, *purge, *dryRun); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func runKey(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "tampilkan perubahan tanpa menulis file")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var do func(*install.Host) error
	switch {
	case pos[0] == "add" && len(pos) == 2:
		do = func(h *install.Host) error { return h.KeyAdd(pos[1], *dryRun) }
	case pos[0] == "list" && len(pos) == 1 && !*dryRun:
		do = func(h *install.Host) error { return h.KeyList() }
	case pos[0] == "remove" && len(pos) == 2:
		do = func(h *install.Host) error { return h.KeyRemove(pos[1], *dryRun) }
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	h, err := newHost(stdout)
	if err != nil {
		return fail(stderr, err)
	}
	if err := do(h); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func runDoctor(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	h, err := newHost(stdout)
	if err != nil {
		return fail(stderr, err)
	}
	ctx, stop := adminContext()
	defer stop()
	if !h.Doctor(ctx) {
		return 1
	}
	return 0
}

func runWatcher(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("watcher", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "tampilkan perubahan tanpa menulis file")
	tokenStdin := fs.Bool("token-stdin", false, "baca token VPS dari stdin, supaya tidak tersimpan di riwayat shell")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var do func(context.Context, *install.Host) error
	switch {
	case pos[0] == "add" && len(pos) == 2:
		if !*tokenStdin {
			fmt.Fprintln(stderr, "aveska: --token-stdin wajib; contoh: sudo aveska watcher add https://watcher.example.com --token-stdin")
			return 2
		}
		token, err := readToken(stdin, stderr)
		if err != nil {
			return fail(stderr, err)
		}
		do = func(ctx context.Context, h *install.Host) error { return h.WatcherAdd(ctx, pos[1], token, *dryRun) }
	case pos[0] == "list" && len(pos) == 1 && !*dryRun && !*tokenStdin:
		do = func(_ context.Context, h *install.Host) error { return h.WatcherList() }
	case pos[0] == "remove" && len(pos) == 2 && !*tokenStdin:
		do = func(ctx context.Context, h *install.Host) error { return h.WatcherRemove(ctx, pos[1], *dryRun) }
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	h, err := newHost(stdout)
	if err != nil {
		return fail(stderr, err)
	}
	ctx, stop := adminContext()
	defer stop()
	if err := do(ctx, h); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func runApp(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "tampilkan perubahan tanpa menulis file")
	path := fs.String("path", "", "folder app, contoh /var/www/portal")
	typ := fs.String("type", "", "laravel atau wordpress")
	phpLog := fs.String("php-log", "", "log PHP tambahan, misalnya error_log pool PHP-FPM app ini")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	addFlags := *path != "" || *typ != "" || *phpLog != ""
	var do func(context.Context, *install.Host) error
	switch {
	case pos[0] == "add" && len(pos) == 2:
		if *path == "" || *typ == "" {
			fmt.Fprintln(stderr, "aveska: --path dan --type wajib; contoh: sudo aveska app add portal --path /var/www/portal --type laravel")
			return 2
		}
		app := config.App{Name: pos[1], Type: *typ, Path: *path, PHPLog: *phpLog}
		do = func(ctx context.Context, h *install.Host) error { return h.AppAdd(ctx, app, *dryRun) }
	case pos[0] == "list" && len(pos) == 1 && !*dryRun && !addFlags:
		do = func(_ context.Context, h *install.Host) error { return h.AppList() }
	case pos[0] == "remove" && len(pos) == 2 && !addFlags:
		do = func(ctx context.Context, h *install.Host) error { return h.AppRemove(ctx, pos[1], *dryRun) }
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	h, err := newHost(stdout)
	if err != nil {
		return fail(stderr, err)
	}
	ctx, stop := adminContext()
	defer stop()
	if err := do(ctx, h); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// stdin is replaced in tests.
var stdin io.Reader = os.Stdin

// readToken reads one line from r. On a terminal it asks for the token
// first; the token is never echoed back.
func readToken(r io.Reader, prompt io.Writer) (string, error) {
	if f, ok := r.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprint(prompt, "Tempel token VPS dari watcher, lalu tekan Enter: ")
		}
	}
	line, err := bufio.NewReader(io.LimitReader(r, 4096)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "", errors.New("token kosong; kirim lewat stdin, misalnya: sudo aveska watcher add <url> --token-stdin < token.txt")
	}
	return line, nil
}
