package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func qemuBinary() (string, error) {
	for _, c := range []string{"qemu-system-x86_64", "qemu-kvm", "/usr/libexec/qemu-kvm"} {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("qemu not found: install it with `sudo dnf install qemu-kvm qemu-img`")
}

func qemuImg(args ...string) error {
	out, err := exec.Command("qemu-img", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("qemu-img %s: %v: %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

func nodePID(n Node) int {
	b, err := os.ReadFile(pidPath(n))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return 0
	}
	// Guard against a recycled pid: the process must be our qemu.
	cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if !bytes.Contains(cmdline, []byte(pidPath(n))) {
		return 0
	}
	return pid
}

func isRunning(n Node) bool { return nodePID(n) != 0 }

// startNode boots a VM from the given system disk. seed is an optional
// cloud-init ISO, only used while building the base image.
func startNode(n Node, disk, seed string) error {
	if isRunning(n) {
		return fmt.Errorf("%s is already running", n.Name)
	}
	qemu, err := qemuBinary()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(runDir(), 0o755); err != nil {
		return err
	}
	for _, f := range []string{serialPath(n), monitorPath(n), pidPath(n)} {
		os.Remove(f)
	}
	peer := 3 - n.Idx
	base := portBase()
	mac := func(nic int) string { return fmt.Sprintf("52:54:00:25:%02d:%02d", n.Idx, nic) }
	dgram := func(id string, off int) string {
		return fmt.Sprintf("dgram,id=%s,local.type=inet,local.host=127.0.0.1,local.port=%d,remote.type=inet,remote.host=127.0.0.1,remote.port=%d",
			id, base+off+n.Idx, base+off+peer)
	}
	args := []string{
		"-name", "rhcsa-" + n.Name,
		"-machine", "q35,accel=kvm",
		"-cpu", "host",
		"-smp", "2",
		"-m", strconv.Itoa(memoryMB()),
		"-drive", "file=" + disk + ",if=virtio,format=qcow2,discard=unmap",
	}
	for _, d := range extraDisks {
		if fileExists(extraDisk(n, d)) {
			args = append(args, "-drive", "file="+extraDisk(n, d)+",if=virtio,format=qcow2,discard=unmap")
		}
	}
	if seed != "" {
		args = append(args, "-drive", "file="+seed+",media=cdrom,readonly=on")
	}
	args = append(args,
		"-netdev", fmt.Sprintf("user,id=mgmt,hostfwd=tcp:127.0.0.1:%d-:22,hostfwd=tcp:127.0.0.1:%d-:%d", n.SSHPort(), n.AgentPort(), agentGuestPort),
		"-device", "virtio-net-pci,netdev=mgmt,mac="+mac(0),
		"-netdev", dgram("lan", 20),
		"-device", "virtio-net-pci,netdev=lan,mac="+mac(1),
		"-netdev", dgram("lan2", 30),
		"-device", "virtio-net-pci,netdev=lan2,mac="+mac(2),
		"-device", "virtio-rng-pci",
		"-display", "none",
		"-chardev", fmt.Sprintf("socket,id=ser0,path=%s,server=on,wait=off,logfile=%s,logappend=off", serialPath(n), consoleLog(n)),
		"-serial", "chardev:ser0",
		"-monitor", fmt.Sprintf("unix:%s,server=on,wait=off", monitorPath(n)),
		"-pidfile", pidPath(n),
		"-daemonize",
	)
	out, err := exec.Command(qemu, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "Could not access KVM") || strings.Contains(msg, "/dev/kvm") {
			msg += "\n(KVM is not usable: check that virtualization is enabled and you can open /dev/kvm)"
		}
		return fmt.Errorf("starting %s: %v: %s", n.Name, err, msg)
	}
	return nil
}

func stopNode(n Node) {
	pid := nodePID(n)
	if pid == 0 {
		return
	}
	syscall.Kill(pid, syscall.SIGTERM)
	for i := 0; i < 50; i++ {
		if syscall.Kill(pid, 0) != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	os.Remove(pidPath(n))
	os.Remove(serialPath(n))
	os.Remove(monitorPath(n))
}

// hardReset presses the VM's reset button: an immediate reboot without
// asking the guest, for when you cannot log in.
func hardReset(n Node) error {
	if !isRunning(n) {
		return fmt.Errorf("%s is not running", n.Name)
	}
	conn, err := net.DialTimeout("unix", monitorPath(n), 3*time.Second)
	if err != nil {
		return fmt.Errorf("cannot reach the VM monitor of %s: %v", n.Name, err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	conn.Read(buf) // banner
	if _, err := conn.Write([]byte("system_reset\n")); err != nil {
		return err
	}
	conn.Read(buf)
	return nil
}

// powerOff shuts the guest down cleanly (used after building a base image).
func powerOff(n Node, port int) {
	pid := nodePID(n)
	if pid == 0 {
		return
	}
	runScript(n, port, "sync; systemctl poweroff", 20*time.Second)
	for i := 0; i < 600; i++ {
		if syscall.Kill(pid, 0) != nil {
			os.Remove(pidPath(n))
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	stopNode(n)
}

// freshDisks throws away the node's writable state: a new overlay on top of
// the base image and blank extra disks.
func freshDisks(n Node) error {
	if err := os.MkdirAll(runDir(), 0o755); err != nil {
		return err
	}
	os.Remove(diskPath(n))
	if err := qemuImg("create", "-q", "-f", "qcow2", "-b", basePath(n), "-F", "qcow2", diskPath(n)); err != nil {
		return err
	}
	for _, d := range extraDisks {
		os.Remove(extraDisk(n, d))
		if err := qemuImg("create", "-q", "-f", "qcow2", extraDisk(n, d), extraDiskSize); err != nil {
			return err
		}
	}
	return nil
}

// resetNode returns a node to its clean state and waits until it is usable.
func resetNode(n Node) error {
	if !fileExists(baseOK(n)) {
		return fmt.Errorf("the lab is not built yet: run `rhcsa-lab setup` first")
	}
	stopNode(n)
	if err := freshDisks(n); err != nil {
		return err
	}
	if err := startNode(n, diskPath(n), ""); err != nil {
		return err
	}
	if err := waitAgent(n, 3*time.Minute); err != nil {
		return err
	}
	return waitBooted(n, 2*time.Minute)
}

// ensureUp starts a node if it is not running, keeping its current disks.
func ensureUp(n Node) error {
	if isRunning(n) {
		return nil
	}
	if !fileExists(diskPath(n)) {
		return resetNode(n)
	}
	if err := startNode(n, diskPath(n), ""); err != nil {
		return err
	}
	if err := waitAgent(n, 3*time.Minute); err != nil {
		return err
	}
	return waitBooted(n, 2*time.Minute)
}

// forNodes runs fn on several nodes at once and returns the first error.
func forNodes(names []string, fn func(Node) error) error {
	var wg sync.WaitGroup
	errs := make([]error, len(names))
	for i, name := range names {
		n := mustNode(name)
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fn(n)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("%s: %w", names[i], err)
		}
	}
	return nil
}

// rebootNode restarts the guest and waits for it to come back. An error means
// the node did not boot to a state the grader can reach.
func rebootNode(n Node) error {
	before := bootID(n)
	if before == "" {
		return fmt.Errorf("%s is not reachable", n.Name)
	}
	runScript(n, n.AgentPort(), "systemctl reboot", 15*time.Second)
	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		if !isRunning(n) {
			return fmt.Errorf("%s powered off instead of rebooting", n.Name)
		}
		if id := bootID(n); id != "" && id != before {
			return waitBooted(n, 3*time.Minute)
		}
	}
	return fmt.Errorf("%s did not come back after the reboot", n.Name)
}

func bootID(n Node) string {
	out, code, err := runScript(n, n.AgentPort(), "cat /proc/sys/kernel/random/boot_id", 8*time.Second)
	if err != nil || code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

// waitBooted waits until systemd has finished starting units.
func waitBooted(n Node, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, _, err := runScript(n, n.AgentPort(), "systemctl is-system-running", 8*time.Second)
		if err == nil {
			switch strings.TrimSpace(out) {
			case "running", "degraded":
				return nil
			}
		}
		time.Sleep(1500 * time.Millisecond)
	}
	return fmt.Errorf("%s is still starting up after %s", n.Name, timeout)
}

func cmdStatus() {
	for _, n := range allNodes {
		state := red("stopped")
		if !fileExists(baseOK(n)) {
			state = yellow("not built (run `rhcsa-lab setup`)")
		} else if isRunning(n) {
			state = green("running")
			if !agentUp(n) {
				state = yellow("running, but not reachable (booting, or stuck: try `rhcsa-lab console " + n.Name + "`)")
			}
		}
		fmt.Printf("%s  %-8s lab address %s   ssh: rhcsa-lab ssh %s\n", bold(n.Name), "", n.IP, n.Name)
		fmt.Printf("        %s\n", state)
	}
	if entries, err := filepath.Glob(filepath.Join(runDir(), "*.qcow2")); err == nil && len(entries) > 0 {
		var total int64
		for _, e := range entries {
			if st, err := os.Stat(e); err == nil {
				total += st.Size()
			}
		}
		fmt.Printf("disk used by the running lab: %d MiB\n", total>>20)
	}
}
