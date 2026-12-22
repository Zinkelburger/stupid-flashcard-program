package main

import (
	"bytes"
	"fmt"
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

// crashed reports whether the node's qemu died. When it ends in an orderly
// way, as when the guest powers off, it removes its pid file.
func crashed(n Node) bool { return !isRunning(n) && fileExists(pidPath(n)) }

// revive starts a node again whose qemu crashed. What the guest had written
// to its disks is still there.
func revive(n Node) error {
	info("the virtual machine of %s crashed, which is not your doing: starting it again...", n.Name)
	return startNode(n, diskPath(n), "")
}

// startNode boots a VM from the given system disk. seed is an optional
// cloud-init ISO, only used while building the base image.
func startNode(n Node, disk, seed string, extra ...string) error {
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
	// The disks of a task are thrown away afterwards, so nothing has to wait
	// for the host's disk: only a crash of the host could lose data. The base
	// image is built with the safe default.
	disks := ",if=virtio,format=qcow2,discard=unmap"
	if seed == "" {
		disks += ",cache=unsafe"
	}
	args := []string{
		"-name", "rhcsa-" + n.Name,
		"-machine", "q35,accel=kvm",
		// The chipset's watchdog would reset a guest that has not loaded its
		// driver after about 55 seconds: in the middle of a root password
		// reset, or of a slow boot.
		"-action", "watchdog=none",
		"-cpu", "host",
		"-smp", "2",
		"-m", strconv.Itoa(memoryMB()),
		"-drive", "file=" + disk + disks,
	}
	for _, d := range extraDisks {
		if fileExists(extraDisk(n, d)) {
			args = append(args, "-drive", "file="+extraDisk(n, d)+disks)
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
		"-qmp", fmt.Sprintf("unix:%s,server=on,wait=off", monitorPath(n)),
		"-pidfile", pidPath(n),
		"-daemonize",
	)
	out, err := exec.Command(qemu, append(args, extra...)...).CombinedOutput()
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
	// Not done until the process is gone: it holds locks on the disks.
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		syscall.Kill(pid, sig)
		for i := 0; i < 100 && syscall.Kill(pid, 0) == nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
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
	_, err := monitor(n, "system_reset", 5*time.Second)
	return err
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
	// The disk records this path. A scratch lab reaches the base through a
	// link that is gone later, while the saved clean node lives on.
	base, err := filepath.EvalSymlinks(basePath(n))
	if err != nil {
		return err
	}
	if err := qemuImg("create", "-q", "-f", "qcow2", "-b", base, "-F", "qcow2", diskPath(n)); err != nil {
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
	if !warmReady(n) {
		if err := makeWarm(n); err != nil {
			info("could not save a clean %s (%v): booting it instead", n.Name, err)
		}
	}
	stopNode(n)
	if warmReady(n) {
		err := warmStart(n)
		if err == nil {
			return nil
		}
		info("the saved %s does not resume (%v): booting it instead", n.Name, err)
		warmFailed(n)
		stopNode(n)
	}
	return coldStart(n)
}

// coldStart boots a node from clean disks and waits until it is usable.
func coldStart(n Node) error {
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
	if err := waitUp(n, 3*time.Minute); err != nil {
		return err
	}
	return waitBooted(n, 2*time.Minute)
}

// waitUp waits for a node to answer, but not once it has stopped in a repair
// shell, where only the console helps.
func waitUp(n Node, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if !isRunning(n) {
			return fmt.Errorf("%s is powered off", n.Name)
		}
		if agentUp(n) {
			return nil
		}
		if mode := repairShell(n, lastBoot(n)); mode != "" {
			return fmt.Errorf("%s stopped in %s mode instead of booting", n.Name, mode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not become reachable within %s", n.Name, timeout)
		}
		time.Sleep(time.Second)
	}
}

// lastBoot is where on the console the latest boot begins.
func lastBoot(n Node) int64 {
	b, _ := os.ReadFile(consoleLog(n))
	return int64(max(0, bytes.LastIndex(b, []byte("Linux version"))))
}

// syncDisks has the guest write out what it still keeps in memory, before
// the lab cuts the power. Without a working login it goes through the
// kernel's own key combination, Alt-SysRq-s.
func syncDisks(n Node) {
	if _, code, err := runScript(n, n.AgentPort(), "sync", 15*time.Second); err == nil && code == 0 {
		return
	}
	if _, err := monitor(n, "sendkey alt-sysrq-s", 5*time.Second); err == nil {
		time.Sleep(2 * time.Second)
	}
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
	// The learner may have rebooted it a moment ago.
	before := bootID(n)
	if before == "" && waitUp(n, 2*time.Minute) == nil {
		before = bootID(n)
	}
	if !isRunning(n) {
		return fmt.Errorf("%s is powered off", n.Name)
	}
	printed := consoleSize(n)
	if before != "" {
		runScript(n, n.AgentPort(), "systemctl reboot", 15*time.Second)
	} else {
		// Nobody can log in, for example because it waits in a repair shell.
		// What counts is whether it boots now.
		syncDisks(n)
		if err := hardReset(n); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(6 * time.Minute)
	// A shutdown can hang on something that will not stop. That is no fault
	// in what the node boots with, so press the reset button then.
	hung := time.Now().Add(150 * time.Second)
	slow := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		if crashed(n) && revive(n) == nil {
			printed, hung = 0, time.Time{} // a new console log, and a boot of its own
		}
		if !isRunning(n) {
			return fmt.Errorf("%s powered off instead of rebooting", n.Name)
		}
		if mode := repairShell(n, printed); mode != "" {
			return fmt.Errorf("%s stopped in %s mode instead of booting", n.Name, mode)
		}
		if !slow.IsZero() && time.Now().After(slow) {
			info("%s is taking long to come back, still waiting. `rhcsa-lab console %s` in another terminal shows what it is doing.", n.Name, n.Name)
			slow = time.Time{}
		}
		if !hung.IsZero() && time.Now().After(hung) {
			if !kernelStarted(n, printed) && hardReset(n) == nil {
				deadline = time.Now().Add(6 * time.Minute)
			}
			hung = time.Time{}
		}
		if id := bootID(n); id != "" && id != before {
			// If something is still starting after that, the checks say
			// what is missing: the node itself did come back.
			waitBooted(n, 3*time.Minute)
			return nil
		}
	}
	return fmt.Errorf("%s did not come back after the reboot", n.Name)
}

func consoleSize(n Node) int64 {
	st, err := os.Stat(consoleLog(n))
	if err != nil {
		return 0
	}
	return st.Size()
}

// kernelStarted reports whether a kernel began to boot since the console had
// printed that many bytes.
func kernelStarted(n Node, since int64) bool {
	b, err := os.ReadFile(consoleLog(n))
	return err == nil && int64(len(b)) > since && bytes.Contains(b[since:], []byte("Linux version"))
}

// repairShell names the mode when systemd gave up on a normal start and asks
// for the root password on the console. It does not get any further by itself.
func repairShell(n Node, since int64) string {
	b, err := os.ReadFile(consoleLog(n))
	if err != nil || int64(len(b)) <= since {
		return ""
	}
	for _, mode := range []string{"emergency", "rescue"} {
		if bytes.Contains(b[since:], []byte("You are in "+mode+" mode")) {
			return mode
		}
	}
	return ""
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
