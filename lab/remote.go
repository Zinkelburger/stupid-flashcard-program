package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// prelude is put in front of every script the lab runs inside a VM.
const prelude = `export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin
export LC_ALL=C
fail() { echo "$*"; exit 1; }
# pw_ok USER PASSWORD: true when PASSWORD matches the user's stored hash.
pw_ok() {
  python3 -W ignore -c '
import crypt, sys
user, pw = sys.argv[1:3]
for line in open("/etc/shadow"):
    f = line.split(":")
    if f[0] == user:
        sys.exit(0 if len(f[1]) > 3 and crypt.crypt(pw, f[1]) == f[1] else 1)
sys.exit(1)
' "$1" "$2"
}
# mib DEVICE: size of a block device in MiB.
mib() { echo $(( $(blockdev --getsize64 "$1") / 1048576 )); }
# repo_opt REPOID OPTION: value of an option in /etc/yum.repos.d/*.repo.
repo_opt() {
  python3 -c '
import configparser, glob, sys
cp = configparser.RawConfigParser(strict=False)
cp.read(glob.glob("/etc/yum.repos.d/*.repo"))
print(cp.get(sys.argv[1], sys.argv[2], fallback=""))
' "$1" "$2"
}
`

func sshBaseArgs(port int) []string {
	return []string{
		"-F", "/dev/null",
		"-i", keyPath(),
		"-p", strconv.Itoa(port),
		"-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=5",
	}
}

// remoteShell keeps ssh's own exit status, 255, apart from that of a script.
const remoteShell = "bash -s; rc=$?; [ $rc -ne 255 ] || rc=254; exit $rc"

// runScript runs a bash script as root on the node through the given host
// port. It returns the combined output and the script's exit status. err is
// set when the node could not be reached at all.
func runScript(n Node, port int, script string, timeout time.Duration) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args := append(sshBaseArgs(port), "-o", "BatchMode=yes", "root@127.0.0.1", remoteShell)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = strings.NewReader(prelude + script + "\n")
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	if ctx.Err() != nil {
		return out, -1, fmt.Errorf("timed out after %s", timeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code := ee.ExitCode()
		if code == 255 {
			return out, code, fmt.Errorf("cannot reach %s: %s", n.Name, strings.TrimSpace(out))
		}
		return out, code, nil
	}
	if err != nil {
		return out, -1, err
	}
	return out, 0, nil
}

// runOn runs a script through the grader's own sshd. On a busy machine the
// connection itself can time out; the script has not started then, so it is
// safe to try again rather than to grade that as a failure.
func runOn(n Node, script string, timeout time.Duration) (string, int, error) {
	for try := 1; ; try++ {
		out, code, err := runScript(n, n.AgentPort(), script, timeout)
		if err == nil || try == 5 || !isRunning(n) || code != 255 || !notConnected(out) {
			return out, code, err
		}
		time.Sleep(time.Duration(try) * time.Second)
	}
}

type scriptResult struct {
	out  string
	code int
}

// runBatch runs several scripts one after the other over one connection,
// each in a shell of its own with a time limit. When the connection breaks,
// the scripts that had finished are returned with the error.
func runBatch(n Node, scripts []string, each time.Duration) ([]scriptResult, error) {
	var all []scriptResult
	for try := 1; ; try++ {
		results, err := runBatchOnce(n, scripts[len(all):], each)
		all = append(all, results...)
		if len(all) >= len(scripts) {
			return all, nil
		}
		// The connection broke on the way: go on with the rest.
		if try < 3 && crashed(n) && revive(n) == nil && waitUp(n, 3*time.Minute) == nil {
			waitBooted(n, 2*time.Minute)
		}
		if try == 3 || !isRunning(n) || waitAgent(n, time.Minute) != nil {
			return all, err
		}
	}
}

func runBatchOnce(n Node, scripts []string, each time.Duration) ([]scriptResult, error) {
	mark := "lab-" + randomToken(8)
	var b strings.Builder
	for _, s := range scripts {
		fmt.Fprintf(&b, "timeout %d bash -c \"$(echo %s | base64 -d)\" </dev/null 2>&1; printf '\\n%s %%d\\n' $?\n",
			int(each.Seconds()), base64.StdEncoding.EncodeToString([]byte(prelude+s+"\n")), mark)
	}
	out, _, err := runOn(n, b.String(), time.Duration(len(scripts))*each+30*time.Second)
	return splitBatch(out, mark), err
}

func splitBatch(out, mark string) []scriptResult {
	var results []scriptResult
	for {
		body, rest, ok := strings.Cut(out, "\n"+mark+" ")
		if !ok {
			return results
		}
		code, after, ok := strings.Cut(rest, "\n")
		k, err := strconv.Atoi(code)
		if !ok || err != nil {
			return results
		}
		results = append(results, scriptResult{strings.TrimSpace(body), k})
		out = after
	}
}

// notConnected recognises what ssh prints when it gave up before a session
// existed.
func notConnected(out string) bool {
	for _, s := range []string{"during banner exchange", "Connection timed out", "Connection refused", "kex_exchange_identification"} {
		if strings.Contains(out, s) {
			return true
		}
	}
	return false
}

// streamScript runs a script and copies its output to w as it arrives.
func streamScript(n Node, port int, script string, w io.Writer) error {
	args := append(sshBaseArgs(port), "-o", "BatchMode=yes", "root@127.0.0.1", "bash -s")
	cmd := exec.Command("ssh", args...)
	cmd.Stdin = strings.NewReader(prelude + script + "\n")
	cmd.Stdout = w
	cmd.Stderr = w
	return cmd.Run()
}

func portAnswers(n Node, port int) bool {
	_, code, err := runScript(n, port, "true", 8*time.Second)
	return err == nil && code == 0
}

func agentUp(n Node) bool { return portAnswers(n, n.AgentPort()) }

func waitPort(n Node, port int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !isRunning(n) {
			return fmt.Errorf("%s is not running", n.Name)
		}
		if portAnswers(n, port) {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("%s did not become reachable within %s", n.Name, timeout)
}

func waitAgent(n Node, timeout time.Duration) error { return waitPort(n, n.AgentPort(), timeout) }

// holdInterrupt keeps Ctrl-C from ending the lab while another program has
// the terminal. (signal.Ignore would last: signal.Reset does not undo it.)
func holdInterrupt() (release func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT)
	return func() { signal.Stop(ch) }
}

// interactive runs a command attached to the terminal. Ctrl-C goes to the
// command, not to the lab.
func interactive(name string, args ...string) error {
	defer holdInterrupt()()
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// notePassword explains the bare password prompt that ssh shows when the node
// does not know the lab's key, as after a reset of a lost root password.
func notePassword(n Node) {
	if !portAnswers(n, n.SSHPort()) && agentUp(n) {
		info("%s does not take the lab's key. If ssh asks for a password, it is root's password on %s.", n.Name, n.Name)
	}
}

// sshInteractive opens a normal root login on the node, the same way you
// would reach an exam machine. extra is an optional remote command.
func sshInteractive(n Node, extra []string) error {
	if !isRunning(n) {
		return fmt.Errorf("%s is not running (start a task, or `rhcsa-lab up`)", n.Name)
	}
	notePassword(n)
	args := append(sshBaseArgs(n.SSHPort()), "-t", "root@127.0.0.1")
	args = append(args, extra...)
	err := interactive("ssh", args...)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() != 255 {
		return nil // exit status of the remote shell, not our problem
	}
	if err != nil {
		return fmt.Errorf("ssh to %s failed. If sshd or the network is broken on the node, use `console %s`", n.Name, n.Name)
	}
	return nil
}
