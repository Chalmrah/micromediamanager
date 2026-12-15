package main

// Terminal output in the house batch style (~/.claude/terminal-ui-style.md):
// a heading, one dim context line, one row per file, a progress row redrawn in
// place for the file in flight, then a "Done in" summary.

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type glyphSet struct {
	ok, bad, warn, arrow, sep, rule, full, empty, ellipsis string
}

var (
	unicodeGlyphs = glyphSet{"✓", "✗", "!", "→", "·", "─", "█", "░", "…"}
	asciiGlyphs   = glyphSet{"+", "x", "!", "->", "-", "-", "#", ".", "~"}
)

type styles struct {
	bold, dim, red, green, yellow, cyan, reset string
}

// UI owns stdout/stderr for the run. Only one live (redrawn) line exists at a
// time; every permanent line clears it first.
type UI struct {
	tty   bool // stdout and stderr are terminals: redraws allowed
	g     glyphSet
	s     styles
	out   io.Writer
	errw  io.Writer
	live  bool
	last  time.Time
	cols  columns
	start time.Time
}

type columns struct {
	name, action, size, dur int
}

func newUI() *UI {
	u := &UI{out: os.Stdout, errw: os.Stderr, start: time.Now()}
	u.tty = isTerminal(os.Stdout) && isTerminal(os.Stderr)
	if u.tty && os.Getenv("NO_COLOR") == "" {
		u.s = styles{"\x1b[1m", "\x1b[2m", "\x1b[31m", "\x1b[32m", "\x1b[33m", "\x1b[36m", "\x1b[0m"}
	}
	if utf8Locale() && os.Getenv("TERM") != "linux" {
		u.g = unicodeGlyphs
	} else {
		u.g = asciiGlyphs
	}
	u.cols = columns{name: 30, action: 9, size: 15, dur: 6}
	return u
}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}

// utf8Locale follows the C library's precedence: the first non-empty of
// LC_ALL, LC_CTYPE and LANG decides the charmap.
func utf8Locale() bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := strings.ToLower(os.Getenv(k)); v != "" {
			return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
		}
	}
	return false
}

func (u *UI) termWidth() int {
	if !u.tty {
		return 1 << 16
	}
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 {
		return 80
	}
	return int(ws.Col)
}

func (u *UI) clearLive() {
	if u.live {
		fmt.Fprint(u.out, "\r\x1b[K")
		u.live = false
	}
}

// liveLine redraws the single live line, clipped to the terminal width before
// any styling so an escape code is never cut in half. Throttled to ~10/s.
func (u *UI) liveLine(text string, dim bool, force bool) {
	if !u.tty {
		return
	}
	if !force && time.Since(u.last) < 100*time.Millisecond {
		return
	}
	u.last = time.Now()
	text = clip(text, u.termWidth()-1, u.g.ellipsis)
	if dim {
		text = u.s.dim + text + u.s.reset
	}
	fmt.Fprint(u.out, "\r\x1b[K"+text)
	u.live = true
}

// ruleWidth is fixed so the opening and closing rules match, whatever the
// columns turn out to be.
func (u *UI) ruleWidth() int {
	if tw := u.termWidth(); tw < 70 {
		return tw
	}
	return 70
}

func (u *UI) heading(title string) {
	u.clearLive()
	t := u.g.rule + u.g.rule + " " + title + " "
	n := u.ruleWidth() - utf8.RuneCountInString(t)
	if n < 3 {
		n = 3
	}
	fmt.Fprintf(u.out, "\n%s%s%s%s%s\n", u.s.bold, u.s.cyan, t, strings.Repeat(u.g.rule, n), u.s.reset)
}

func (u *UI) context(parts []string, flag string) {
	u.clearLive()
	line := u.s.dim + strings.Join(parts, " "+u.g.sep+" ") + u.s.reset
	if flag != "" {
		line += u.s.dim + " " + u.g.sep + " " + u.s.reset + u.s.yellow + flag + u.s.reset
	}
	fmt.Fprintln(u.out, line)
}

// setColumns sizes the name column to the longest name, capped so a full row
// fits the terminal, and the size column to "<src> → <src>".
func (u *UI) setColumns(names []string, sizeLabels []string) {
	maxName := 20
	for _, n := range names {
		if l := utf8.RuneCountInString(n); l > maxName {
			maxName = l
		}
	}
	maxSize := 6
	for _, s := range sizeLabels {
		if len(s) > maxSize {
			maxSize = len(s)
		}
	}
	u.cols.size = 2*maxSize + 2 + utf8.RuneCountInString(u.g.arrow)
	fixed := 2 + 2 + u.cols.action + 2 + u.cols.size + 2 + u.cols.dur
	if room := u.termWidth() - 1 - fixed; maxName > room {
		maxName = room
	}
	if maxName < 20 {
		maxName = 20
	}
	u.cols.name = maxName
}

type rowKind int

const (
	rowOK rowKind = iota
	rowFail
	rowWarn
	rowPlanned // dry run: what would happen
)

// row prints a finished item. For rowFail, detail replaces the size and
// duration columns.
func (u *UI) row(kind rowKind, name, action, size, dur, detail string) {
	u.clearLive()
	var glyph, colour string
	w := u.out
	switch kind {
	case rowOK:
		glyph, colour = u.g.ok, u.s.green
	case rowFail:
		glyph, colour = u.g.bad, u.s.red
	case rowWarn:
		glyph, colour = u.g.warn, u.s.yellow
	case rowPlanned:
		glyph, colour = u.g.sep, u.s.dim
	}
	name = pad(clip(name, u.cols.name, u.g.ellipsis), u.cols.name)
	line := colour + glyph + u.s.reset + " " + name + "  " + u.s.dim + pad(action, u.cols.action) + u.s.reset + "  "
	if kind == rowFail {
		line += u.s.red + detail + u.s.reset
	} else {
		line += u.s.dim + pad(size, u.cols.size) + "  " + fmt.Sprintf("%*s", u.cols.dur, dur) + u.s.reset
		line = strings.TrimRight(line, " ")
	}
	fmt.Fprintln(w, line)
}

// progress redraws the in-flight row: name, bar, percent, then extra.
func (u *UI) progress(name string, pct float64, extra string, force bool) {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	cells := int(pct / 5)
	bar := strings.Repeat(u.g.full, cells) + strings.Repeat(u.g.empty, 20-cells)
	text := "  " + pad(clip(name, u.cols.name, u.g.ellipsis), u.cols.name) + "  " + bar + fmt.Sprintf("  %3.0f%%", pct)
	if extra != "" {
		text += "  " + extra
	}
	u.liveLine(text, false, force)
}

// status redraws the dim status line (used while matching files).
func (u *UI) status(text string) {
	u.liveLine("  "+text, true, false)
}

// summaryLine prints one outcome line under the Done heading. Failures and
// warnings go to stderr; detail lines follow indented and uncoloured.
func (u *UI) summaryLine(kind rowKind, parts []string, detail ...string) {
	u.clearLive()
	glyph, colour, w := u.g.ok, u.s.green, u.out
	switch kind {
	case rowFail:
		glyph, colour, w = u.g.bad, u.s.red, u.errw
	case rowWarn:
		glyph, colour, w = u.g.warn, u.s.yellow, u.errw
	case rowPlanned:
		glyph, colour = u.g.sep, u.s.dim
	}
	fmt.Fprintf(w, "%s%s %s%s\n", colour, glyph, strings.Join(parts, " "+u.g.sep+" "), u.s.reset)
	for _, d := range detail {
		fmt.Fprintf(w, "  %s\n", d)
	}
}

// fatal is the house err(): a red headline on stderr, indented detail lines,
// then exit 1.
func (u *UI) fatal(msg string, detail ...string) {
	u.errLine(msg, detail...)
	os.Exit(1)
}

func (u *UI) errLine(msg string, detail ...string) {
	u.clearLive()
	fmt.Fprintf(u.errw, "%s%s %s%s\n", u.s.red, u.g.bad, msg, u.s.reset)
	for _, d := range detail {
		fmt.Fprintf(u.errw, "  %s\n", d)
	}
}

func (u *UI) arrowSize(src, dst string) string {
	if dst == "" {
		return src
	}
	return src + " " + u.g.arrow + " " + dst
}

func clip(s string, n int, ellipsis string) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	e := utf8.RuneCountInString(ellipsis)
	r := []rune(s)
	if n <= e {
		return string(r[:n])
	}
	return string(r[:n-e]) + ellipsis
}

func pad(s string, n int) string {
	if l := utf8.RuneCountInString(s); l < n {
		return s + strings.Repeat(" ", n-l)
	}
	return s
}

// human formats bytes in decimal units: 512 B, 34 KB, 12 MB, 24.1 GB, 1.3 TB.
func human(b int64) string {
	f := float64(b)
	switch {
	case f >= 1e12:
		return fmt.Sprintf("%.1f TB", f/1e12)
	case f >= 1e9:
		return fmt.Sprintf("%.1f GB", f/1e9)
	case f >= 1e6:
		return fmt.Sprintf("%.0f MB", f/1e6)
	case f >= 1e3:
		return fmt.Sprintf("%.0f KB", f/1e3)
	}
	return fmt.Sprintf("%d B", b)
}

// duration formats as 4s, 1m 08s, 1h 02m.
func duration(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	switch {
	case s >= 3600:
		return fmt.Sprintf("%dh %02dm", s/3600, s%3600/60)
	case s >= 60:
		return fmt.Sprintf("%dm %02ds", s/60, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

// clock formats an ETA as 0:29 or 1:02:10.
func clock(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func tildify(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
