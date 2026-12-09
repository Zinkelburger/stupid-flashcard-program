package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// Node is one practice VM.
type Node struct {
	Name string
	Idx  int
	IP   string // address on the lab network (eth1)
}

var allNodes = []Node{
	{Name: "node1", Idx: 1, IP: "172.25.250.10"},
	{Name: "node2", Idx: 2, IP: "172.25.250.11"},
}

const (
	imageURL    = "https://repo.almalinux.org/almalinux/10/cloud/x86_64/images/AlmaLinux-10-GenericCloud-latest.x86_64.qcow2"
	checksumURL = "https://repo.almalinux.org/almalinux/10/cloud/x86_64/images/CHECKSUM"
	imageName   = "AlmaLinux-10-GenericCloud-latest.x86_64.qcow2"

	agentGuestPort = 61022 // the grader's own sshd inside each VM
	rootPassword   = "redhat"
)

func nodeByName(name string) (Node, bool) {
	for _, n := range allNodes {
		if n.Name == name {
			return n, true
		}
	}
	return Node{}, false
}

func mustNode(name string) Node {
	n, ok := nodeByName(name)
	if !ok {
		die("unknown node %q (use node1 or node2)", name)
	}
	return n
}

func labHome() string {
	if h := os.Getenv("RHCSA_LAB_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		die("cannot find home directory: %v", err)
	}
	return filepath.Join(home, ".local", "share", "rhcsa-lab")
}

func portBase() int {
	if v := os.Getenv("RHCSA_LAB_PORTBASE"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 1024 && p < 60000 {
			return p
		}
	}
	return 2200
}

func memoryMB() int {
	if v := os.Getenv("RHCSA_LAB_MEM"); v != "" {
		if m, err := strconv.Atoi(v); err == nil && m >= 1024 {
			return m
		}
	}
	return 2048
}

// SSHPort is the host port forwarded to the VM's normal sshd (port 22).
func (n Node) SSHPort() int { return portBase() + n.Idx }

// AgentPort is the host port forwarded to the grader's sshd in the VM.
func (n Node) AgentPort() int { return portBase() + 10 + n.Idx }

func (n Node) FQDN() string { return n.Name + ".lab.example.com" }

func imagesDir() string { return filepath.Join(labHome(), "images") }
func baseDir() string   { return filepath.Join(labHome(), "base") }
func runDir() string    { return filepath.Join(labHome(), "run") }
func keyPath() string   { return filepath.Join(labHome(), "keys", "id_ed25519") }

func imagePath() string         { return filepath.Join(imagesDir(), imageName) }
func basePath(n Node) string    { return filepath.Join(baseDir(), n.Name+".qcow2") }
func baseOK(n Node) string      { return filepath.Join(baseDir(), n.Name+".ok") }
func diskPath(n Node) string    { return filepath.Join(runDir(), n.Name+".qcow2") }
func pidPath(n Node) string     { return filepath.Join(runDir(), n.Name+".pid") }
func serialPath(n Node) string  { return filepath.Join(runDir(), n.Name+".serial") }
func monitorPath(n Node) string { return filepath.Join(runDir(), n.Name+".monitor") }
func consoleLog(n Node) string  { return filepath.Join(runDir(), n.Name+".console.log") }
func progressPath() string      { return filepath.Join(labHome(), "progress.json") }
func sessionPath() string       { return filepath.Join(labHome(), "session.json") }
func extraDisk(n Node, d string) string {
	return filepath.Join(runDir(), fmt.Sprintf("%s-%s.qcow2", n.Name, d))
}

// Extra blank disks attached to every node, in device order after vda.
var extraDisks = []string{"vdb", "vdc", "vdd"}

const extraDiskSize = "5G"
