package main

import (
	"bufio"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed provision/*.sh
var provisionFS embed.FS

func checkDeps() error {
	var missing []string
	if _, err := qemuBinary(); err != nil {
		missing = append(missing, "qemu-kvm")
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		missing = append(missing, "qemu-img")
	}
	for _, b := range []string{"ssh", "ssh-keygen"} {
		if _, err := exec.LookPath(b); err != nil {
			missing = append(missing, "openssh-clients")
			break
		}
	}
	if isoTool() == "" {
		missing = append(missing, "genisoimage (or xorriso)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing programs: %s\n  on Fedora: sudo dnf install qemu-kvm qemu-img openssh-clients genisoimage", strings.Join(missing, ", "))
	}
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("cannot open /dev/kvm (%v): enable virtualization in the firmware, or add yourself to the kvm group", err)
	}
	f.Close()
	return nil
}

func isoTool() string {
	for _, b := range []string{"genisoimage", "mkisofs", "xorriso"} {
		if p, err := exec.LookPath(b); err == nil {
			return p
		}
	}
	return ""
}

func ensureKey() error {
	if fileExists(keyPath()) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(keyPath()), 0o700); err != nil {
		return err
	}
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "rhcsa-lab", "-f", keyPath()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ssh-keygen: %v: %s", err, out)
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func expectedChecksum() (string, error) {
	resp, err := http.Get(checksumURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%s: %s", checksumURL, resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[1] == imageName {
			return f[0], nil
		}
	}
	return "", fmt.Errorf("no checksum for %s in %s", imageName, checksumURL)
}

// ensureImage downloads the AlmaLinux 10 cloud image once and verifies it.
func ensureImage() error {
	marker := imagePath() + ".verified"
	if fileExists(imagePath()) && fileExists(marker) {
		return nil
	}
	if err := os.MkdirAll(imagesDir(), 0o755); err != nil {
		return err
	}
	if !fileExists(imagePath()) {
		fmt.Println("Downloading the AlmaLinux 10 cloud image (about 500 MB)...")
		resp, err := http.Get(imageURL)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("%s: %s", imageURL, resp.Status)
		}
		tmp := imagePath() + ".part"
		f, err := os.Create(tmp)
		if err != nil {
			return err
		}
		pw := &progressWriter{total: resp.ContentLength}
		_, err = io.Copy(io.MultiWriter(f, pw), resp.Body)
		f.Close()
		fmt.Println()
		if err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, imagePath()); err != nil {
			return err
		}
	}
	want, err := expectedChecksum()
	if err != nil {
		return fmt.Errorf("cannot fetch the image checksum: %w", err)
	}
	got, err := sha256File(imagePath())
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("image checksum mismatch (got %s, want %s): delete %s and run setup again", got, want, imagePath())
	}
	return os.WriteFile(marker, []byte(got+"\n"), 0o644)
}

type progressWriter struct {
	total, done int64
	last        time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if time.Since(p.last) > 500*time.Millisecond {
		p.last = time.Now()
		if p.total > 0 {
			fmt.Printf("\r  %d / %d MiB", p.done>>20, p.total>>20)
		} else {
			fmt.Printf("\r  %d MiB", p.done>>20)
		}
	}
	return len(b), nil
}

func makeSeed(n Node, dir string) (string, error) {
	pub, err := os.ReadFile(keyPath() + ".pub")
	if err != nil {
		return "", err
	}
	userData := fmt.Sprintf(`#cloud-config
hostname: %s
ssh_pwauth: true
disable_root: false
chpasswd:
  expire: false
  users:
    - {name: root, password: %s, type: text}
users:
  - name: root
    ssh_authorized_keys:
      - %s
runcmd:
  - [sh, -c, 'echo PermitRootLogin yes > /etc/ssh/sshd_config.d/01-permitrootlogin.conf; systemctl reload sshd']
`, n.Name, rootPassword, strings.TrimSpace(string(pub)))
	metaData := fmt.Sprintf("instance-id: rhcsa-%s\nlocal-hostname: %s\n", n.Name, n.Name)
	if err := os.WriteFile(filepath.Join(dir, "user-data"), []byte(userData), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "meta-data"), []byte(metaData), 0o644); err != nil {
		return "", err
	}
	iso := filepath.Join(dir, "seed.iso")
	tool := isoTool()
	var cmd *exec.Cmd
	if strings.HasSuffix(tool, "xorriso") {
		cmd = exec.Command(tool, "-as", "mkisofs", "-quiet", "-output", iso, "-volid", "cidata", "-joliet", "-rock", "user-data", "meta-data")
	} else {
		cmd = exec.Command(tool, "-quiet", "-output", iso, "-volid", "cidata", "-joliet", "-rock", "user-data", "meta-data")
	}
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the cloud-init disk: %v: %s", err, out)
	}
	return iso, nil
}

type prefixWriter struct {
	prefix string
	buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := strings.IndexByte(string(p.buf), '\n')
		if i < 0 {
			break
		}
		fmt.Printf("%s %s\n", dim(p.prefix), string(p.buf[:i]))
		p.buf = p.buf[i+1:]
	}
	return len(b), nil
}

// buildBase boots the cloud image once, configures it and keeps the result
// as the node's clean state.
func buildBase(n Node) error {
	stopNode(n)
	if err := os.MkdirAll(baseDir(), 0o755); err != nil {
		return err
	}
	os.Remove(baseOK(n))
	os.Remove(basePath(n))
	os.Remove(diskPath(n)) // it only fits the old base image
	if err := qemuImg("create", "-q", "-f", "qcow2", "-b", imagePath(), "-F", "qcow2", basePath(n), "20G"); err != nil {
		return err
	}
	for _, d := range extraDisks {
		os.Remove(extraDisk(n, d))
	}
	tmp, err := os.MkdirTemp("", "rhcsa-seed-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	seed, err := makeSeed(n, tmp)
	if err != nil {
		return err
	}
	if err := startNode(n, basePath(n), seed); err != nil {
		return err
	}
	defer stopNode(n)
	w := &prefixWriter{prefix: n.Name + " │"}
	fmt.Fprintf(w, "first boot...\n")
	if err := waitPort(n, n.SSHPort(), 5*time.Minute); err != nil {
		return err
	}
	if _, _, err := runScript(n, n.SSHPort(), "cloud-init status --wait >/dev/null 2>&1; true", 5*time.Minute); err != nil {
		return err
	}
	script := fmt.Sprintf("NODE=%s\nIDX=%d\nIP=%s\n", n.Name, n.Idx, n.IP)
	for _, name := range []string{"common.sh", n.Name + ".sh"} {
		b, err := provisionFS.ReadFile("provision/" + name)
		if err != nil {
			continue // no node-specific script
		}
		if err := streamScript(n, n.SSHPort(), script+string(b), w); err != nil {
			return fmt.Errorf("provisioning with %s failed: %v", name, err)
		}
	}
	// A firewall reload in this first boot puts eth0 back in the default
	// zone until NetworkManager re-activates it; move it once more so the
	// grader port can be tested now. After a reboot it is right by itself.
	runScript(n, n.SSHPort(), "firewall-cmd -q --zone=trusted --change-interface=eth0; sync", time.Minute)
	if !portAnswers(n, n.AgentPort()) {
		return fmt.Errorf("grader access did not come up on %s", n.Name)
	}
	fmt.Fprintf(w, "shutting down...\n")
	powerOff(n, n.SSHPort())
	return os.WriteFile(baseOK(n), []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644)
}

func cmdSetup(args []string) {
	force := contains(args, "--rebuild")
	if err := checkDeps(); err != nil {
		die("%v", err)
	}
	if err := ensureKey(); err != nil {
		die("%v", err)
	}
	if err := ensureImage(); err != nil {
		die("%v", err)
	}
	var todo []string
	for _, n := range allNodes {
		if force || !fileExists(baseOK(n)) {
			todo = append(todo, n.Name)
		}
	}
	if len(todo) == 0 {
		fmt.Println("The lab is already built. `rhcsa-lab setup --rebuild` builds it again from scratch.")
		return
	}
	fmt.Printf("Building %s (installs packages inside the VMs; takes a few minutes)...\n", strings.Join(todo, " and "))
	if err := forNodes(todo, buildBase); err != nil {
		die("%v", err)
	}
	os.Remove(sessionPath())
	fmt.Println(green("Lab built.") + " Start practising with `rhcsa-lab`.")
}
