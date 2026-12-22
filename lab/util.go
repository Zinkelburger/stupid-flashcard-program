package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
)

var useColor = func() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return term.IsTerminal(int(os.Stdout.Fd()))
}()

func paint(code, s string) string {
	if !useColor {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func bold(s string) string   { return paint("1", s) }
func dim(s string) string    { return paint("2", s) }
func green(s string) string  { return paint("32", s) }
func red(s string) string    { return paint("31", s) }
func yellow(s string) string { return paint("33", s) }
func cyan(s string) string   { return paint("36", s) }

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "rhcsa-lab: "+format+"\n", a...)
	os.Exit(1)
}

func info(format string, a ...any) {
	fmt.Printf(dim("· "+format)+"\n", a...)
}

func randomToken(nbytes int) string {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		die("no randomness: %v", err)
	}
	return hex.EncodeToString(b)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// A name of its own, so two programs writing at once cannot mix, and on
	// the disk before it takes the old file's place.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

var labLock struct {
	sync.Mutex
	depth int
	file  *os.File
}

// lockLab keeps other copies of the program from starting or grading a task
// on the same nodes. The lock ends with the process at the latest.
func lockLab() (unlock func()) {
	labLock.Lock()
	defer labLock.Unlock()
	if labLock.depth == 0 {
		os.MkdirAll(labHome(), 0o755)
		f, err := os.OpenFile(filepath.Join(labHome(), "lock"), os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			die("%v", err)
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			info("waiting for the rhcsa-lab in another terminal to finish what it is doing...")
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
				die("locking the lab: %v", err)
			}
		}
		labLock.file = f
	}
	labLock.depth++
	return func() {
		labLock.Lock()
		defer labLock.Unlock()
		if labLock.depth--; labLock.depth == 0 {
			labLock.file.Close()
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

func fmtDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm%02ds", m, s)
}

func fmtDue(t time.Time) string {
	d := time.Until(t)
	switch {
	case d <= 0:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes())+1)
	case d < 36*time.Hour:
		return fmt.Sprintf("in %d h", int(d.Hours())+1)
	default:
		return fmt.Sprintf("in %d days", int(d.Hours()/24+0.5))
	}
}

var stdin = bufio.NewReader(os.Stdin)

// history is what the up arrow walks through at the lab prompt.
type history struct {
	lines []string
	off   bool // answers to yes/no questions are not worth recalling
}

func (h *history) Add(s string) {
	if h.off || strings.TrimSpace(s) == "" {
		return
	}
	if k := len(h.lines); k > 0 && h.lines[k-1] == s {
		return
	}
	h.lines = append(h.lines, s)
}

func (h *history) Len() int {
	if h.off {
		return 0
	}
	return len(h.lines)
}

func (h *history) At(i int) string { return h.lines[len(h.lines)-1-i] }

// keyboard is the terminal as the line editor sees it. Ctrl-C clears the
// line (Ctrl-K, Ctrl-U), as in a shell, instead of ending the input.
type keyboard struct{ pending []byte }

func (k *keyboard) Read(p []byte) (int, error) {
	if len(k.pending) == 0 {
		buf := make([]byte, 128)
		n, err := os.Stdin.Read(buf)
		if n == 0 {
			return 0, err
		}
		for _, b := range buf[:n] {
			if b == 0x03 {
				k.pending = append(k.pending, 0x0b, 0x15)
			} else {
				k.pending = append(k.pending, b)
			}
		}
	}
	// One line at a time: the editor of this prompt drops what follows its
	// line, and pasted lines are meant for the next prompts.
	line := k.pending
	if i := bytes.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i+1]
	}
	n := copy(p, line)
	k.pending = k.pending[n:]
	return n, nil
}

func (k *keyboard) Write(p []byte) (int, error) { return os.Stdout.Write(p) }

var (
	promptHistory = &history{}
	promptKeys    = &keyboard{}
)

// onTerminal reports whether a person is at the keyboard and screen.
func onTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// prompt asks a question and reads one line; ok is false at end of input.
func prompt(p string) (line string, ok bool) { return readLine(p, false) }

// promptCommand reads a command line that the up arrow can bring back.
func promptCommand(p string) (line string, ok bool) { return readLine(p, true) }

// readLine reads one line with the usual editing keys: arrows, Home and End,
// Ctrl-A/E/K/U/W, and history. Input that is not a terminal is read plainly.
func readLine(p string, remember bool) (string, bool) {
	fd := int(os.Stdin.Fd())
	var cooked *term.State
	if onTerminal() {
		cooked, _ = term.MakeRaw(fd)
	}
	if cooked == nil {
		fmt.Print(p)
		s, err := stdin.ReadString('\n')
		if err != nil && s == "" {
			return "", false
		}
		return strings.TrimSpace(s), true
	}
	defer term.Restore(fd, cooked)
	// A new editor each time: one that was interrupted (Ctrl-D) would not
	// draw its prompt again.
	editor := term.NewTerminal(promptKeys, p)
	editor.History = promptHistory
	if w, h, err := term.GetSize(fd); err == nil {
		editor.SetSize(w, h)
	}
	promptHistory.off = !remember
	line, err := editor.ReadLine()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(line), true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
