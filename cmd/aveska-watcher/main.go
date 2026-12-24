// Command aveska-watcher receives heartbeats, judges alert rules, and sends
// alerts to Telegram.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the watcher VPS may lack zoneinfo for Asia/Jakarta

	"github.com/fndiamd/aveska-collector/internal/buildinfo"
	"github.com/fndiamd/aveska-collector/internal/watcher/alerting"
	"github.com/fndiamd/aveska-collector/internal/watcher/api"
	"github.com/fndiamd/aveska-collector/internal/watcher/notify"
	"github.com/fndiamd/aveska-collector/internal/watcher/token"
	"github.com/fndiamd/aveska-collector/internal/watcher/watchdb"
)

const usage = `pemakaian:
  aveska-watcher serve
  sudo aveska-watcher server token <id> [--name NAMA]
  sudo aveska-watcher server list
  sudo aveska-watcher server remove <id>
  sudo aveska-watcher doctor
  sudo aveska-watcher test-telegram
  aveska-watcher version

serve membaca pengaturan dari environment (systemd: /etc/aveska-watcher/env).
Perintah lain membaca file itu langsung; ganti dengan --env FILE.`

// EnvPath is the settings file systemd loads for serve.
const EnvPath = "/etc/aveska-watcher/env"

// TickEvery is how often the down rule and reminders are judged.
const TickEvery = 15 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// getenv is replaced in tests.
var getenv = os.Getenv

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			break
		}
		v := buildinfo.WatcherVersion{V: buildinfo.ContractVersion, Watcher: buildinfo.Version}
		if err := buildinfo.WriteJSON(stdout, v); err != nil {
			return 1
		}
		return 0
	case "serve":
		if len(args) != 1 {
			break
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		log := slog.New(slog.NewTextHandler(stderr, nil))
		if err := serve(ctx, settingsFrom(getenv), log, nil); err != nil {
			log.Error("serve", "err", err)
			return 1
		}
		return 0
	case "server":
		return runServer(args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(args[1:], stdout, stderr)
	case "test-telegram":
		return runTestTelegram(args[1:], stdout, stderr)
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

// settings are the values of the env file.
type settings struct {
	Listen        string
	DB            string
	TelegramToken string
	TelegramChat  string
	TelegramAPI   string
	Timezone      string
}

func settingsFrom(get func(string) string) settings {
	s := settings{
		Listen:        get("LISTEN"),
		DB:            get("DB"),
		TelegramToken: get("TELEGRAM_BOT_TOKEN"),
		TelegramChat:  get("TELEGRAM_CHAT_ID"),
		TelegramAPI:   get("TELEGRAM_API_URL"),
		Timezone:      get("TIMEZONE"),
	}
	if s.Listen == "" {
		s.Listen = "127.0.0.1:8080"
	}
	if s.DB == "" {
		s.DB = watchdb.DefaultPath
	}
	if s.Timezone == "" {
		s.Timezone = "Asia/Jakarta"
	}
	return s
}

func (s settings) telegram() *notify.Telegram {
	if s.TelegramToken == "" || s.TelegramChat == "" {
		return nil
	}
	return &notify.Telegram{BaseURL: s.TelegramAPI, Token: s.TelegramToken, ChatID: s.TelegramChat}
}

// serve runs the watcher until ctx ends. ready, when set, receives the
// listening address.
func serve(ctx context.Context, s settings, log *slog.Logger, ready func(addr string)) error {
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return fmt.Errorf("TIMEZONE %q: %w", s.Timezone, err)
	}
	st, err := watchdb.Open(ctx, s.DB)
	if err != nil {
		return fmt.Errorf("open %s: %w", s.DB, err)
	}
	defer st.Close()

	var sender notify.Sender
	if tg := s.telegram(); tg != nil {
		sender = tg
	} else {
		log.Warn("TELEGRAM_BOT_TOKEN or TELEGRAM_CHAT_ID is empty: alerts are recorded but not sent")
	}
	disp := notify.NewDispatcher(st, sender, nil, log)
	eng := alerting.New(alerting.Config{Store: st, Location: loc, Log: log, Wake: disp.Wake})
	srv := &http.Server{
		Handler:           api.New(st, eng.OnHeartbeat, nil, log),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", s.Listen)
	if err != nil {
		return err
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	dispDone := make(chan struct{})
	go func() { disp.Run(ctx); close(dispDone) }()
	log.Info("watcher started", "version", buildinfo.Version, "listen", ln.Addr().String(), "db", s.DB, "telegram", sender != nil)
	if ready != nil {
		ready(ln.Addr().String())
	}

	t := time.NewTicker(TickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			srv.Shutdown(sctx)
			<-dispDone
			log.Info("watcher stopped")
			return nil
		case err := <-served:
			return err
		case <-t.C:
			if err := eng.Tick(ctx); err != nil && ctx.Err() == nil {
				log.Error("judge rules", "err", err)
			}
		}
	}
}

// loadEnvFile reads KEY=VALUE lines like systemd's EnvironmentFile: blank
// lines and # comments are skipped and matching quotes are removed.
func loadEnvFile(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out, nil
}

// adminSettings reads the env file for commands run by the admin. Values in
// the process environment win, so a single value can be tried out.
func adminSettings(path string) (settings, error) {
	file, err := loadEnvFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, os.ErrPermission) {
			return settings{}, fmt.Errorf("%s hanya terbaca oleh root; jalankan dengan sudo", path)
		}
		return settings{}, err
	}
	return settingsFrom(func(k string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return file[k]
	}), nil
}

// fixOwner gives database files created by root back to the owner of the
// data folder, so the service can still open them.
func fixOwner(dbPath string) {
	if os.Geteuid() != 0 {
		return
	}
	uid, gid, err := statOwner(dbDir(dbPath))
	if err != nil || uid == 0 {
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Lchown(dbPath+suffix, uid, gid)
	}
}

func dbDir(p string) string {
	if i := strings.LastIndexByte(p, '/'); i > 0 {
		return p[:i]
	}
	return "."
}

func statOwner(path string) (int, int, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, errors.New("owner not available")
	}
	return int(s.Uid), int(s.Gid), nil
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "aveska-watcher:", err)
	return 1
}

var serverID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// parseMixed parses flags that may appear after positional arguments.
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

func runServer(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envPath := fs.String("env", EnvPath, "file pengaturan")
	name := fs.String("name", "", "nama VPS di pesan alert, misalnya db-prod-1")
	pos, err := parseMixed(fs, args)
	if err != nil || len(pos) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch {
	case pos[0] == "token" && len(pos) == 2:
	case pos[0] == "remove" && len(pos) == 2 && *name == "":
	case pos[0] == "list" && len(pos) == 1 && *name == "":
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if len(pos) == 2 && !serverID.MatchString(pos[1]) {
		return fail(stderr, fmt.Errorf("id VPS %q tidak valid: pakai huruf, angka, - atau _, maksimal 64", pos[1]))
	}
	if len(*name) > 80 || strings.ContainsAny(*name, "\r\n\t") {
		return fail(stderr, errors.New("--name maksimal 80 karakter dalam satu baris"))
	}
	s, err := adminSettings(*envPath)
	if err != nil {
		return fail(stderr, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := watchdb.Open(ctx, s.DB)
	if err != nil {
		return fail(stderr, fmt.Errorf("buka %s: %w", s.DB, err))
	}
	defer fixOwner(s.DB)
	defer st.Close()
	now := time.Now()
	switch pos[0] {
	case "token":
		tok := token.New(token.PrefixVPS)
		created, err := st.SetServerToken(ctx, pos[1], *name, token.Hash(tok), now.Unix())
		if err != nil {
			return fail(stderr, err)
		}
		if !created {
			fmt.Fprintf(stdout, "Token baru untuk VPS %s. Token lama langsung tidak berlaku.\n", pos[1])
		} else {
			fmt.Fprintf(stdout, "VPS %s didaftarkan.\n", pos[1])
		}
		fmt.Fprintf(stdout, "Token ini hanya ditampilkan sekali:\n\n%s\n\n", tok)
		fmt.Fprintf(stdout, "Di VPS yang dipantau, jalankan lalu tempel token di atas:\n  sudo aveska watcher add https://<alamat-watcher> --token-stdin\n")
	case "remove":
		if err := st.RemoveServer(ctx, pos[1], now.Unix()); errors.Is(err, watchdb.ErrNotFound) {
			return fail(stderr, fmt.Errorf("VPS %s tidak terdaftar", pos[1]))
		} else if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintf(stdout, "VPS %s dihapus. Tokennya tidak berlaku lagi dan alert aktifnya ditutup tanpa pesan.\n", pos[1])
	case "list":
		list, err := st.Servers(ctx)
		if err != nil {
			return fail(stderr, err)
		}
		if len(list) == 0 {
			fmt.Fprintln(stdout, "Belum ada VPS. Daftarkan dengan: sudo aveska-watcher server token <id> --name <nama>")
		}
		for _, srv := range list {
			fmt.Fprintf(stdout, "%-12s %-20s %s\n", srv.ID, srv.Name, describeServer(srv, now))
		}
	}
	return 0
}

func describeServer(srv watchdb.ServerState, now time.Time) string {
	if srv.LastHeartbeatAt == nil {
		return "belum pernah mengirim heartbeat"
	}
	age := now.Sub(time.Unix(*srv.LastHeartbeatAt, 0)).Truncate(time.Second)
	text := fmt.Sprintf("heartbeat %s lalu", age)
	if age >= alerting.DownAfter {
		text += " (dianggap mati)"
	}
	if srv.RAM != nil {
		text += fmt.Sprintf(", RAM %.1f%%", *srv.RAM)
	}
	if srv.Disk != nil {
		text += fmt.Sprintf(", disk %.1f%%", *srv.Disk)
	}
	if srv.Collector != "" {
		text += ", collector " + srv.Collector
	}
	return text
}

func runTestTelegram(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("test-telegram", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envPath := fs.String("env", EnvPath, "file pengaturan")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	s, err := adminSettings(*envPath)
	if err != nil {
		return fail(stderr, err)
	}
	tg := s.telegram()
	if tg == nil {
		return fail(stderr, fmt.Errorf("isi TELEGRAM_BOT_TOKEN dan TELEGRAM_CHAT_ID di %s", *envPath))
	}
	if err := tg.Send(context.Background(), "[TES] Notifikasi aveska-watcher berhasil. Alert akan dikirim ke chat ini."); err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintln(stdout, "Pesan tes terkirim. Cek Telegram.")
	return 0
}
