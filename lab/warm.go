package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Every task starts from the same clean node. Booting it takes a while, so
// the lab boots it once, saves the running machine (memory and disks), and
// afterwards resumes that instead. Reboots during a task are real ones.
//
// A saved machine only fits the qemu, the memory size and the base image it
// was made with. When it does not, or will not resume, it is made again.

const warmTag = "clean"

func warmDir() string            { return filepath.Join(labHome(), "warm") }
func warmMark(n Node) string     { return filepath.Join(warmDir(), n.Name+".json") }
func warmFile(run string) string { return filepath.Join(warmDir(), filepath.Base(run)) }

// nodeDisks lists the node's writable disks.
func nodeDisks(n Node) []string {
	out := []string{diskPath(n)}
	for _, d := range extraDisks {
		out = append(out, extraDisk(n, d))
	}
	return out
}

// warmKey describes what a saved machine depends on.
func warmKey(n Node) string {
	qemu, _ := qemuBinary()
	version, _ := exec.Command(qemu, "--version").Output()
	line, _, _ := strings.Cut(string(version), "\n")
	built, _ := os.ReadFile(baseOK(n))
	return fmt.Sprintf("%s|%d MB|%s", line, memoryMB(), strings.TrimSpace(string(built)))
}

func warmReady(n Node) bool {
	var key string
	return readJSON(warmMark(n), &key) == nil && key == warmKey(n)
}

// warmLock guards a saved machine against another lab process that shares it.
func warmLock(n Node, how int) (unlock func(), err error) {
	if err := os.MkdirAll(warmDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(warmDir(), n.Name+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// warmFailed notes that a saved machine did not come up. On a busy computer
// that can be plain slowness, so it takes two times in a row to discard it.
func warmFailed(n Node) {
	note := warmMark(n) + ".failed"
	if fileExists(note) {
		os.Remove(warmMark(n))
		os.Remove(note)
		return
	}
	os.WriteFile(note, nil, 0o644)
}

// makeWarm boots a clean node once and saves it.
func makeWarm(n Node) error {
	unlock, err := warmLock(n, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer unlock()
	if warmReady(n) {
		return nil // another process saved it while this one waited
	}
	info("saving a clean %s (once; later starts take seconds)...", n.Name)
	os.Remove(warmMark(n))
	stopNode(n)
	if err := coldStart(n); err != nil {
		return err
	}
	time.Sleep(5 * time.Second) // let the last services settle
	if _, _, err := runOn(n, "sync", time.Minute); err != nil {
		return err
	}
	reply, err := monitor(n, "savevm "+warmTag, 15*time.Minute)
	if err != nil {
		return err
	}
	if reply != "" { // savevm only speaks up when it fails
		return fmt.Errorf("saving %s: %s", n.Name, reply)
	}
	stopNode(n)
	for _, d := range nodeDisks(n) {
		if err := copyFile(d, warmFile(d)); err != nil {
			return err
		}
		if out, err := exec.Command("qemu-img", "snapshot", "-l", warmFile(d)).CombinedOutput(); err != nil || !strings.Contains(string(out), " "+warmTag+" ") {
			return fmt.Errorf("the saved %s is damaged", filepath.Base(d))
		}
	}
	return writeJSON(warmMark(n), warmKey(n))
}

// warmStart resumes the saved machine.
func warmStart(n Node) error {
	if err := os.MkdirAll(runDir(), 0o755); err != nil {
		return err
	}
	unlock, err := warmLock(n, syscall.LOCK_SH)
	if err != nil {
		return err
	}
	for _, d := range nodeDisks(n) {
		if err := copyFile(warmFile(d), d); err != nil {
			unlock()
			return err
		}
	}
	unlock()
	if err := startNode(n, diskPath(n), "", "-loadvm", warmTag); err != nil {
		return err
	}
	if err := waitAgent(n, 90*time.Second); err != nil {
		return err
	}
	// Its clock still shows the moment it was saved. The jump to today makes
	// the daily log rotation due, which must not run while a task is being
	// prepared: it moves the logs and reloads rsyslog.
	_, code, err := runOn(n, fmt.Sprintf("date -s @%d >/dev/null || exit 1; timeout 30 systemctl start logrotate.service; true", time.Now().Unix()), time.Minute)
	if err == nil && code != 0 {
		err = fmt.Errorf("cannot set the clock of %s", n.Name)
	}
	if err == nil {
		os.Remove(warmMark(n) + ".failed")
	}
	return err
}

// copyFile copies a disk image, sharing the blocks where the file system can.
// The source is flushed first: a copy that looks for holes can take data that
// is not on the disk yet for one.
func copyFile(from, to string) error {
	if f, err := os.Open(from); err == nil {
		f.Sync()
		f.Close()
	}
	out, err := exec.Command("cp", "--reflink=auto", "--sparse=never", "-f", from, to).CombinedOutput()
	if err != nil {
		return fmt.Errorf("copying %s: %v: %s", from, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// monitor gives the VM one monitor command and returns what it printed. It
// goes through qemu's JSON protocol, where the end of an answer is certain.
func monitor(n Node, command string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("unix", monitorPath(n), 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("cannot reach the VM monitor of %s: %v", n.Name, err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(timeout))
	in, out := json.NewDecoder(conn), json.NewEncoder(conn)
	call := func(name string, args map[string]string) (string, error) {
		request := map[string]any{"execute": name}
		if args != nil {
			request["arguments"] = args
		}
		if err := out.Encode(request); err != nil {
			return "", err
		}
		for {
			var reply struct {
				Return json.RawMessage `json:"return"`
				Error  *struct {
					Desc string `json:"desc"`
				} `json:"error"`
			}
			if err := in.Decode(&reply); err != nil {
				return "", fmt.Errorf("the VM monitor of %s: %v", n.Name, err)
			}
			if reply.Error != nil {
				return "", fmt.Errorf("the VM monitor of %s: %s", n.Name, reply.Error.Desc)
			}
			if reply.Return != nil { // everything else is an event
				var text string
				json.Unmarshal(reply.Return, &text)
				return strings.TrimSpace(text), nil
			}
		}
	}
	if _, err := call("qmp_capabilities", nil); err != nil {
		return "", err
	}
	return call("human-monitor-command", map[string]string{"command-line": command})
}
