package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// The lab shell is an ordinary root login on a node in which the lab's own
// commands (check, submit, hint, ...) also work. Inside the VM they are one
// small script: it prints the command to the terminal wrapped in a private
// escape sequence. The lab, which passes the shell's output through to the
// screen, takes the sequence out and acts on it.

const (
	labSeqStart = "\x1b]5379;" // an OSC number no terminal uses
	labSeqEnd   = 0x07
	guestBin    = "/run/lab/bin" // tmpfs: nothing a task could trip over on disk
)

// guestCommands are the lab commands that exist under their own name in the
// shell. Everything else goes through `lab <command>`.
var guestCommands = []string{"check", "submit", "hint", "solution", "ask", "task", "video", "why"}

const guestScript = `#!/bin/bash
# Part of rhcsa-lab. Passes a lab command (check, submit, hint, ...) to the
# lab on your own machine, which reads it from this terminal's output.
cmd=${0##*/}
if [ "$cmd" = lab ]; then
  cmd=${1:-help}
  [ $# -gt 0 ] && shift
fi
if [ -z "$LAB_SHELL" ]; then
  echo "$cmd: lab commands work in the shell that rhcsa-lab opens. Go back to it, or run 'rhcsa-lab $cmd' on your own machine." >&2
  exit 1
fi
if [ -n "$TMUX$STY" ]; then
  echo "$cmd: lab commands do not get through tmux or screen. Detach first, or run 'rhcsa-lab $cmd' on your own machine." >&2
  exit 1
fi
if [ "$cmd" = ask ] && [ $# -eq 0 ]; then
  read -e -r -p 'Question (Enter for "what should I look at next?"): ' q </dev/tty && set -- "$q"
fi
{
  printf '\033]5379;%s;' "$LAB_SHELL"
  printf '%s\0' "$cmd" "$@" | base64 -w0
  printf '\007'
} 2>/dev/null >/dev/tty || {
  echo "$cmd: this shell has no terminal to reach the lab through." >&2
  exit 1
}
`

// installGuestCommands puts the lab commands into the node. It goes through
// the grader's sshd and is repeated for every shell, because /run is empty
// again after a reboot.
func installGuestCommands(n Node) error {
	script := "set -e\ninstall -d -m 755 /run/lab " + guestBin + "\n" +
		"cat > " + guestBin + "/lab <<'LAB_SCRIPT_END'\n" + guestScript + "LAB_SCRIPT_END\n" +
		"chmod 755 " + guestBin + "/lab\n" +
		"for c in " + strings.Join(guestCommands, " ") + "; do ln -sf lab " + guestBin + "/$c; done\n"
	out, code, err := runOn(n, script, 20*time.Second)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("preparing the shell on %s failed:\n%s", n.Name, lastLines(out, 5))
	}
	return nil
}

// seqFilter copies a shell's output to the screen and takes the lab's escape
// sequences out of it. A sequence can arrive split over several writes.
type seqFilter struct {
	out    io.Writer
	token  string
	handle func(args []string) (stop bool)
	buf    []byte
	seen   bool // the shell printed something: the login worked
	stop   bool // the lab is ending the shell: show nothing more
}

func (f *seqFilter) Write(p []byte) (int, error) {
	if f.stop {
		return len(p), nil
	}
	if len(p) > 0 {
		f.seen = true
	}
	f.buf = append(f.buf, p...)
	start := []byte(labSeqStart)
	for !f.stop {
		i := bytes.Index(f.buf, start)
		if i < 0 {
			// Hold back a tail that could be the beginning of a sequence.
			keep := 0
			for k := min(len(start)-1, len(f.buf)); k > 0; k-- {
				if bytes.HasSuffix(f.buf, start[:k]) {
					keep = k
					break
				}
			}
			f.out.Write(f.buf[:len(f.buf)-keep])
			f.buf = append(f.buf[:0], f.buf[len(f.buf)-keep:]...)
			break
		}
		f.out.Write(f.buf[:i])
		body := f.buf[i+len(start):]
		j := bytes.IndexByte(body, labSeqEnd)
		if j < 0 {
			if len(body) > 16384 { // never ends: not one of ours
				f.out.Write(f.buf[i:])
				f.buf = f.buf[:0]
			} else {
				f.buf = append(f.buf[:0], f.buf[i:]...)
			}
			break
		}
		payload := string(body[:j])
		f.buf = append([]byte(nil), body[j+1:]...)
		if args := f.decode(payload); len(args) > 0 {
			f.stop = f.handle(args)
		}
	}
	return len(p), nil
}

// decode returns the command words of a sequence, or nil when it did not
// come from this shell's lab script.
func (f *seqFilter) decode(payload string) []string {
	token, b64, ok := strings.Cut(payload, ";")
	if !ok || token != f.token {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

// flush writes out what was held back, once the shell has ended.
func (f *seqFilter) flush() {
	if !f.stop && len(f.buf) > 0 {
		f.out.Write(f.buf)
	}
	f.buf = nil
}

// newlines makes "\n" start a new line again for as long as the lab itself
// prints into a terminal that ssh has put in raw mode. Only output is
// changed: the keys still go to the shell untouched.
func newlines() (undo func()) {
	fd := int(os.Stdout.Fd())
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return func() {}
	}
	raw := *t
	t.Oflag |= unix.OPOST | unix.ONLCR
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, t); err != nil {
		return func() {}
	}
	return func() { unix.IoctlSetTermios(fd, unix.TCSETS, &raw) }
}

func printShellHelp(t *Task) {
	fmt.Println(dim("  This is a root shell on the node: every command works as usual. The lab adds:"))
	fmt.Println(dim("  check            grade now, no reboot, nothing recorded"))
	fmt.Println(dim("  submit           reboot if the task needs it, grade, and schedule the next review"))
	fmt.Println(dim("  why              what the failed checks are about and where to look"))
	fmt.Println(dim("  hint             next hint        solution   show the commands and why"))
	fmt.Println(dim("  ask <question>   ask the tutor about this task (`ask` alone lets you type it freely)"))
	fmt.Println(dim("  task  video      the task text again, the review video for the topic"))
	fmt.Println(dim("  lab time         time spent against the budget"))
	fmt.Println(dim("  lab restart      clean nodes, same values        lab again  same task, new values"))
	fmt.Println(dim("  lab skip         leave it for later"))
	fmt.Println(dim("  lab console [node] | lab reboot [node]   the VM's console; its reset button"))
	fmt.Println(dim("  lab ssh node2    this shell on the other node    lab quit   leave the lab"))
	fmt.Println(dim("  exit             the lab prompt (`ssh` there comes back)"))
}

// waitForShell gives a node that is rebooting a minute and a half to come
// back, so `ssh` right after a `reboot` just works. Ctrl-C stops the wait.
func waitForShell(n Node) bool {
	if agentUp(n) {
		return true
	}
	info("waiting for %s to come up (Ctrl-C stops waiting)...", n.Name)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT)
	defer signal.Stop(stop)
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) && isRunning(n) {
		select {
		case <-stop:
			return false
		case <-time.After(time.Second):
		}
		if agentUp(n) {
			// The grader's sshd answers first; the normal one is ready
			// once the boot has finished.
			waitBooted(n, 30*time.Second)
			return true
		}
	}
	return false
}

// labShell opens a root login on the node with the lab's commands in it.
// It returns the lab command that has to end the shell to run (submit, skip,
// console, ...), or "" when the learner left the shell.
func labShell(n Node, t *Task, s *Session) (string, error) {
	if !isRunning(n) {
		return "", fmt.Errorf("%s is not running (`restart` gives you clean nodes)", n.Name)
	}
	broken := fmt.Errorf("ssh could not log in to %s. If the task broke sshd, the network or root's login, work from `console %s`", n.Name, n.Name)
	if !waitForShell(n) || installGuestCommands(n) != nil {
		return "", fmt.Errorf("%s is not answering (still booting, or stuck in emergency mode): `console %s` shows it", n.Name, n.Name)
	}
	notePassword(n)
	token := randomToken(8)
	remote := "LAB_SHELL=" + token + " PROMPT_COMMAND='history -a' PATH=$PATH:" + guestBin + " exec bash -l"
	cmd := exec.Command("ssh", append(sshBaseArgs(n.SSHPort()), "-t", "root@127.0.0.1", remote)...)
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}

	fmt.Println(dim("── root shell on " + n.Name + " · check · why · submit · hint · solution · ask · task · `lab` lists the rest · `exit` for the lab prompt ──"))
	fd := int(os.Stdin.Fd())
	saved, _ := term.GetState(fd)
	defer holdInterrupt()()
	if err := cmd.Start(); err != nil {
		return "", err
	}

	ended := ""         // the command that ends the shell
	solutionOK := false // `solution` was asked for once already
	f := &seqFilter{out: os.Stdout, token: token}
	f.handle = func(args []string) bool {
		name := strings.ToLower(args[0])
		rest := strings.Join(args[1:], " ")
		if !s.refresh() { // the lab prompt's loop says so and moves on
			ended = "task"
			cmd.Process.Signal(syscall.SIGTERM)
			return true
		}
		switch name {
		case "submit", "done", "grade", "restart", "again", "skip", "quit", "q", "console", "c", "reboot", "ssh", "s", "next", "n":
			if (name == "next" || name == "n") && !s.Recorded {
				break
			}
			// These need the shell out of the way: close it and let the
			// lab prompt's loop run the command.
			ended = strings.TrimSpace(name + " " + rest)
			cmd.Process.Signal(syscall.SIGTERM)
			return true
		}
		defer newlines()()
		switch name {
		case "help", "?", "h":
			printShellHelp(t)
		case "next", "n":
			fmt.Println("Not graded yet: `submit` first, or `lab skip` to leave it for later.")
		default:
			confirm := func() bool {
				if solutionOK {
					return true
				}
				solutionOK = true
				fmt.Println("Seeing the solution counts this attempt as failed. `solution` once more shows it.")
				return false
			}
			if !quickCommand(t, s, name, rest, confirm) {
				fmt.Printf("No lab command %q. `lab` lists them.\n", name)
			}
		}
		return false
	}
	io.Copy(f, out)
	f.flush()
	err = cmd.Wait()
	if saved != nil {
		term.Restore(fd, saved)
	}
	if ended != "" {
		return ended, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 255 {
		if !f.seen {
			return "", broken
		}
		// The login worked and then the connection went: a reboot, a
		// network change, a stopped sshd.
		fmt.Println()
		fmt.Println(dim("The connection to " + n.Name + " closed."))
	}
	return "", nil
}
