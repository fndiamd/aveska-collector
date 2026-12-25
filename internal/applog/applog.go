// Package applog turns Laravel and PHP error logs into error occurrences
// with a fingerprint, so repeats of one error form one group. Lines arrive one
// at a time; a record with a stack trace spans several lines and is emitted
// when the next record starts or when Flush is called.
package applog

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/fndiamd/aveska-collector/internal/redact"
)

// Error is one occurrence.
type Error struct {
	At          time.Time
	Type        string
	Message     string // redacted, one line, at most MessageMax bytes
	Location    string
	Fingerprint string
}

// MessageMax bounds the stored message.
const MessageMax = 300

// maxRecord bounds the lines kept for one record.
const maxRecord = 200

// Format of a log.
type Format int

const (
	// Laravel is storage/logs/laravel*.log (Monolog line format).
	Laravel Format = iota + 1
	// PHP is the PHP error_log format, used by WordPress debug.log and
	// PHP-FPM pools.
	PHP
)

// Parser assembles records of one log.
type Parser struct {
	Format Format
	// Loc is the time zone of timestamps without an offset.
	Loc *time.Location
	// Now is used when a timestamp cannot be read.
	Now func() time.Time

	lines []string
	out   []Error
}

// Line feeds one line without its newline.
func (p *Parser) Line(l string) {
	if p.startsRecord(l) {
		p.flush()
	} else if len(p.lines) == 0 {
		return // continuation of a record read before, or noise
	}
	if len(p.lines) < maxRecord {
		p.lines = append(p.lines, l)
	}
}

// Flush ends the pending record and returns every error found since the
// last call.
func (p *Parser) Flush() []Error {
	p.flush()
	out := p.out
	p.out = nil
	return out
}

// Take returns the errors of finished records without ending the pending
// one, for when the reader stopped mid-file.
func (p *Parser) Take() []Error {
	out := p.out
	p.out = nil
	return out
}

func (p *Parser) startsRecord(l string) bool {
	if !strings.HasPrefix(l, "[") {
		return false
	}
	switch p.Format {
	case Laravel:
		return reLaravelHead.MatchString(l)
	case PHP:
		return rePHPHead.MatchString(l)
	}
	return false
}

func (p *Parser) flush() {
	if len(p.lines) == 0 {
		return
	}
	var e Error
	var ok bool
	switch p.Format {
	case Laravel:
		e, ok = p.laravel(p.lines)
	case PHP:
		e, ok = p.php(p.lines)
	}
	p.lines = p.lines[:0]
	if ok {
		e.Message = redact.Line(e.Message, MessageMax)
		e.Fingerprint = Fingerprint(e.Type, e.Message, e.Location)
		p.out = append(p.out, e)
	}
}

func (p *Parser) loc() *time.Location {
	if p.Loc == nil {
		return time.Local
	}
	return p.Loc
}

func (p *Parser) now() time.Time {
	if p.Now == nil {
		return time.Now()
	}
	return p.Now()
}

var (
	reLaravelHead = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(\.\d+)?([+-]\d{2}:?\d{2}|Z)?\] [^\s.]+\.([A-Z]+): `)
	// The exception in Monolog context, JSON-escaped:
	// {"exception":"[object] (Illuminate\\Database\\QueryException(code: 2002): msg at /path/File.php:825)
	reLaravelException = regexp.MustCompile(`"exception":"\[object\] \(([A-Za-z_\\][A-Za-z0-9_\\]*)\(code: [^)]*\): (.*?) at (/[^"]*?\.php):(\d+)\)`)
	reFrame            = regexp.MustCompile(`^#\d+ (/\S+?\.php)\(\d+\)`)
)

var laravelLevels = map[string]bool{"ERROR": true, "CRITICAL": true, "ALERT": true, "EMERGENCY": true}

func (p *Parser) laravel(lines []string) (Error, bool) {
	head := lines[0]
	m := reLaravelHead.FindStringSubmatch(head)
	if m == nil || !laravelLevels[m[4]] {
		return Error{}, false
	}
	e := Error{At: p.parseLaravelTime(m[1], m[3])}
	rest := head[len(m[0]):]
	msg := rest
	if i := strings.Index(rest, ` {"`); i >= 0 {
		msg = rest[:i]
	}
	msg = strings.TrimSuffix(strings.TrimSuffix(msg, " []"), " []")
	e.Message = msg
	e.Type = m[4]
	throwFile := ""
	if x := reLaravelException.FindStringSubmatch(head); x != nil {
		class := strings.ReplaceAll(x[1], `\\`, `\`)
		e.Type = class[strings.LastIndexByte(class, '\\')+1:]
		if strings.TrimSpace(e.Message) == "" {
			e.Message = strings.ReplaceAll(x[2], `\\`, `\`)
		}
		throwFile = x[3]
	}
	var frames []string
	for _, l := range lines[1:] {
		if f := reFrame.FindStringSubmatch(l); f != nil {
			frames = append(frames, f[1])
		}
	}
	e.Location = location(throwFile, frames)
	return e, true
}

func (p *Parser) parseLaravelTime(ts, zone string) time.Time {
	ts = strings.Replace(ts, "T", " ", 1)
	var t time.Time
	var err error
	switch {
	case zone == "Z":
		t, err = time.Parse("2006-01-02 15:04:05", ts)
	case zone != "":
		if !strings.Contains(zone, ":") {
			zone = zone[:3] + ":" + zone[3:]
		}
		t, err = time.Parse("2006-01-02 15:04:05-07:00", ts+zone)
	default:
		t, err = time.ParseInLocation("2006-01-02 15:04:05", ts, p.loc())
	}
	if err != nil {
		return p.now()
	}
	return t
}

var (
	rePHPHead = regexp.MustCompile(`^\[(\d{2}-[A-Za-z]{3}-\d{4} \d{2}:\d{2}:\d{2})(?: ([A-Za-z_/+-]+[A-Za-z0-9_/+-]*))?\] `)
	// PHP Fatal error:  Uncaught Exception: msg in /path/file.php:12
	rePHPError    = regexp.MustCompile(`PHP (Fatal error|Parse error|Recoverable fatal error|Catchable fatal error):\s+(.*)`)
	rePHPUncaught = regexp.MustCompile(`^Uncaught ([A-Za-z_\\][A-Za-z0-9_\\]*):? (.*?) in (/\S+?\.php)(?::| on line )(\d+)`)
	rePHPIn       = regexp.MustCompile(`^(.*?) in (/\S+?\.php)(?::| on line )(\d+)`)
)

func (p *Parser) php(lines []string) (Error, bool) {
	head := lines[0]
	m := rePHPHead.FindStringSubmatch(head)
	if m == nil {
		return Error{}, false
	}
	x := rePHPError.FindStringSubmatch(head[len(m[0]):])
	if x == nil {
		return Error{}, false // warnings, notices, deprecations
	}
	e := Error{At: p.parsePHPTime(m[1], m[2]), Type: x[1]}
	body := strings.TrimSuffix(strings.TrimSpace(x[2]), `"`) // FPM quotes child output
	file := ""
	if u := rePHPUncaught.FindStringSubmatch(body); u != nil {
		e.Type = u[1][strings.LastIndexByte(u[1], '\\')+1:]
		e.Message, file = u[2], u[3]
	} else if in := rePHPIn.FindStringSubmatch(body); in != nil {
		e.Message, file = in[1], in[2]
	} else {
		e.Message = body
	}
	var frames []string
	for _, l := range lines[1:] {
		if f := reFrame.FindStringSubmatch(strings.TrimSpace(l)); f != nil {
			frames = append(frames, f[1])
		}
	}
	e.Location = location(file, frames)
	return e, true
}

func (p *Parser) parsePHPTime(ts, zone string) time.Time {
	loc := p.loc()
	if zone != "" {
		if l, err := time.LoadLocation(zone); err == nil {
			loc = l
		}
	}
	t, err := time.ParseInLocation("02-Jan-2006 15:04:05", ts, loc)
	if err != nil {
		return p.now()
	}
	return t
}

var reWPPart = regexp.MustCompile(`/wp-content/(plugins|themes|mu-plugins)/([^/]+)`)

// location names where an error comes from: the WordPress plugin or theme,
// else the first file outside vendor/ (the throw site, then the stack),
// else the throw site itself; as a base name without .php.
func location(throwFile string, frames []string) string {
	files := append([]string{throwFile}, frames...)
	for _, f := range files {
		if m := reWPPart.FindStringSubmatch(f); m != nil {
			kind := "plugin"
			if m[1] == "themes" {
				kind = "theme"
			}
			return kind + ":" + m[2]
		}
	}
	for _, f := range files {
		if f != "" && !strings.Contains(f, "/vendor/") {
			return strings.TrimSuffix(path.Base(f), ".php")
		}
	}
	if throwFile != "" {
		return strings.TrimSuffix(path.Base(throwFile), ".php")
	}
	return ""
}

var (
	reUUID   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reQuoted = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|` + "`[^`]*`")
	reHex    = regexp.MustCompile(`(?i)\b(?:0x)?[0-9a-f]{8,}\b`)
	reNumber = regexp.MustCompile(`\d+(?:\.\d+)?`)
)

// Normalize removes the parts of a message that change between repeats of
// one error: UUIDs, quoted values, long hex strings, and numbers.
func Normalize(msg string) string {
	msg = reUUID.ReplaceAllString(msg, "?")
	msg = reQuoted.ReplaceAllString(msg, "?")
	msg = reHex.ReplaceAllString(msg, "?")
	msg = reNumber.ReplaceAllString(msg, "?")
	return strings.Join(strings.Fields(msg), " ")
}

// Fingerprint is 12 hex characters of SHA-256 over the type, the normalized
// message, and the location.
func Fingerprint(typ, msg, loc string) string {
	sum := sha256.Sum256([]byte(typ + "\x00" + Normalize(msg) + "\x00" + loc))
	return hex.EncodeToString(sum[:6])
}
