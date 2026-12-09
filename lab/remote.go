package main

import (
	"bytes"
	"context"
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

// runScript runs a bash script as root on the node through the given host
// port. It returns the combined output and the script's exit status. err is
// set when the node could not be reached at all.
func runScript(n Node, port int, script string, timeout time.Duration) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args := append(sshBaseArgs(port), "-o", "BatchMode=yes", "root@127.0.0.1", "bash -s")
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

// runOn runs a script through the grader's own sshd.
func runOn(n Node, script string, timeout time.Duration) (string, int, error) {
	return runScript(n, n.AgentPort(), script, timeout)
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

// interactive runs a command attached to the terminal. Ctrl-C goes to the
// command, not to the lab.
func interactive(name string, args ...string) error {
	signal.Ignore(syscall.SIGINT)
	defer signal.Reset(syscall.SIGINT)
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// sshInteractive opens a normal root login on the node, the same way you
// would reach an exam machine. extra is an optional remote command.
func sshInteractive(n Node, extra []string) error {
	if !isRunning(n) {
		return fmt.Errorf("%s is not running (start a task, or `rhcsa-lab up`)", n.Name)
	}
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
