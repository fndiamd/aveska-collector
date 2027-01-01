// Command aveska is the collector that runs on every monitored VPS.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/collector"
	"github.com/fndiamd/aveska-collector/internal/config"
	"github.com/fndiamd/aveska-collector/internal/contract"
	"github.com/fndiamd/aveska-collector/internal/events"
	"github.com/fndiamd/aveska-collector/internal/heartbeat"
	"github.com/fndiamd/aveska-collector/internal/install"
	"github.com/fndiamd/aveska-collector/internal/journal"
	"github.com/fndiamd/aveska-collector/internal/logread"
	"github.com/fndiamd/aveska-collector/internal/packages"
	"github.com/fndiamd/aveska-collector/internal/query"
	"github.com/fndiamd/aveska-collector/internal/store"
)

const usage = `pemakaian:
  aveska serve [--db PATH] [--config PATH]
  aveska query [--db PATH] [snapshot | history <metric> <range> | errors <app> | version]
  aveska doctor
  sudo aveska install --key "ssh-ed25519 ..." [--services nginx,mysql] [--dry-run]
  sudo aveska uninstall [--purge] [--dry-run]
  sudo aveska key add "ssh-ed25519 ..." [--dry-run]
  aveska key list
  sudo aveska key remove <fingerprint> [--dry-run]
  sudo aveska watcher add <url> --token-stdin [--dry-run]
  sudo aveska watcher list
  sudo aveska watcher remove <url> [--dry-run]
  sudo aveska app add <nama> --path <folder> --type laravel|wordpress [--php-log PATH] [--dry-run]
  aveska app list
  sudo aveska app remove <nama> [--dry-run]
  aveska version`

func main() {
	os.Exit(run(os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

type lookupEnv func(string) (string, bool)

func run(args []string, env lookupEnv, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			break
		}
		v := buildinfo.CollectorVersion{V: buildinfo.ContractVersion, Collector: buildinfo.Version}
		if err := buildinfo.WriteJSON(stdout, v); err != nil {
			return 1
		}
		return 0
	case "serve":
		return serve(args[1:], stderr)
	case "query":
		return runQuery(args[1:], env, stdout, stderr)
	case "install":
		return runInstall(args[1:], stdout, stderr)
	case "uninstall":
		return runUninstall(args[1:], stdout, stderr)
	case "key":
		return runKey(args[1:], stdout, stderr)
	case "watcher":
		return runWatcher(args[1:], stdout, stderr)
	case "app":
		return runApp(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], stdout, stderr)
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func serve(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", store.DefaultPath, "file database SQLite")
	cfgPath := fs.String("config", config.DefaultPath, "file konfigurasi")
	interval := fs.Duration("interval", 60*time.Second, "jarak antar sampel")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	if *interval < time.Second {
		fmt.Fprintln(stderr, "--interval minimal 1s")
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("load config", "path", *cfgPath, "err", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	hb := heartbeat.New(cfg.Watchers, nil, log)
	var sender collector.EventSender
	if len(cfg.Watchers) > 0 {
		sender = events.New(cfg.Watchers, nil, log)
	}
	srv := collector.NewServer(collector.Config{
		Readers: readers(cfg),
		ReaderStatus: func(st logread.Status) {
			if err := logread.WriteStatus(filepath.Join(filepath.Dir(*dbPath), logread.StatusFile), st); err != nil {
				log.Warn("write reader status", "err", err)
			}
		},
		Packages: packages.New(packages.Config{Log: log}),
		Events:   sender,
		Interval: *interval,
		Open: func(ctx context.Context) (collector.Saver, error) {
			return store.Open(ctx, *dbPath)
		},
		Log: log,
		Heartbeat: func(ctx context.Context, snap contract.Snapshot) {
			// The status of the previous round, for doctor.
			if len(cfg.Watchers) > 0 {
				if err := heartbeat.WriteStatus(filepath.Join(filepath.Dir(*dbPath), heartbeat.StatusFile), hb.Status()); err != nil {
					log.Warn("write watcher status", "err", err)
				}
			}
			hb.Send(ctx, contract.HeartbeatFrom(snap))
		},
	}, collector.NewSampler(collector.DefaultSources(cfg.Services), log))
	log.Info("collector started", "version", buildinfo.Version, "db", *dbPath, "services", len(cfg.Services), "watchers", len(cfg.Watchers))
	err = srv.Run(ctx)
	hb.Wait()
	if err != nil {
		log.Error("serve", "err", err)
		return 1
	}
	log.Info("collector stopped")
	return 0
}

// readers returns the log sources of the configuration.
func readers(cfg config.Config) []logread.Reader {
	j := journal.Journalctl{}
	return []logread.Reader{
		&logread.SSH{Journal: j, SelfUser: install.User},
		&logread.OOM{Journal: j},
		&logread.Apps{Apps: cfg.Apps},
		&logread.Nginx{Paths: cfg.AccessLogPaths(), Optional: cfg.AccessLogs == nil},
	}
}

// runQuery answers one command. Over SSH the forced command is
// "aveska query" and the requested command arrives in SSH_ORIGINAL_COMMAND;
// locally the command can be given as arguments.
func runQuery(args []string, env lookupEnv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", store.DefaultPath, "file database SQLite")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	line := strings.Join(fs.Args(), " ")
	if orig, ok := env("SSH_ORIGINAL_COMMAND"); ok {
		if fs.NArg() != 0 {
			fmt.Fprintln(stderr, "argumen tidak boleh dipakai bersama SSH_ORIGINAL_COMMAND")
			return 2
		}
		line = orig
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return query.Run(ctx, query.Env{
		Open: func(ctx context.Context) (query.Reader, error) {
			return store.OpenReadOnly(ctx, *dbPath)
		},
		Now: time.Now,
	}, line, stdout)
}
