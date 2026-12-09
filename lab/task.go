package main

import (
	"embed"
	"fmt"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed tasks/*.yaml
var tasksFS embed.FS

// Check is one graded fact about a node.
type Check struct {
	Node        string `yaml:"node"`
	Name        string `yaml:"name"`
	Run         string `yaml:"run"`
	AfterReboot bool   `yaml:"after_reboot"` // only meaningful once the node has rebooted
}

// Task is one hands-on exercise.
type Task struct {
	ID      string            `yaml:"id"`
	Domain  string            `yaml:"domain"`
	Title   string            `yaml:"title"`
	Minutes int               `yaml:"minutes"`
	Nodes   []string          `yaml:"nodes"`  // nodes returned to a clean state before the task
	Reboot  *bool             `yaml:"reboot"` // reboot before grading (default true)
	Exam    *bool             `yaml:"exam"`   // may appear in a mock exam (default true)
	Uses    []string          `yaml:"uses"`   // resources; two exam tasks may not share one
	Console bool              `yaml:"console"`
	Late    bool              `yaml:"late"` // in an exam, set up after the tasks that install packages
	Manual  bool              `yaml:"manual"` // selftest cannot solve it over ssh
	Text    string            `yaml:"text"`
	Setup   map[string]string `yaml:"setup"`
	Checks  []Check           `yaml:"checks"`
	Hints   []string          `yaml:"hints"`
	Solve   map[string]string `yaml:"solve"`   // working commands, per node
	Explain string            `yaml:"explain"` // why, gotchas, where to look it up
	Extra   bool              `yaml:"extra"`   // beyond the published objectives
	Watch   []string          `yaml:"watch"`   // review videos that cover this (keys of videos)
}

func (t *Task) NeedsReboot() bool { return t.Reboot == nil || *t.Reboot }
func (t *Task) InExam() bool      { return t.Exam == nil || *t.Exam }

// CheckNodes lists every node the task grades.
func (t *Task) CheckNodes() []string {
	var out []string
	for _, c := range t.Checks {
		if !contains(out, c.Node) {
			out = append(out, c.Node)
		}
	}
	return out
}

var domainNames = map[string]string{
	"tools":    "Essential tools",
	"users":    "Users and groups",
	"software": "Software",
	"scripts":  "Shell scripts",
	"operate":  "Running systems",
	"network":  "Networking",
	"storage":  "Local storage",
	"fs":       "File systems",
	"deploy":   "Deploy and maintain",
	"security": "Security",
}

// videos are the RHCSA review videos the tasks point to for a walkthrough
// (playlist PLTY9BjMMGESFaq6TYB0E2RsmIxuQaZbFz). Most were recorded on
// RHEL 9; the commands are the same on 10.
var videos = map[string][2]string{
	"openssh":     {"Manage OpenSSH", "WDDkDw3LI3U"},
	"journal":     {"Preserve System Journal", "gbzAVB8ie3Y"},
	"partitions":  {"Manage Partitions", "iaRfl7CIZbM"},
	"filesystems": {"Manage Filesystems", "7Ox0YRnHgIs"},
	"lvm":         {"Logical Volume Manager (LVM) Deep Dive", "liKmfd88V3s"},
	"network1":    {"Manage Network Part 1", "PuyIj0is9bU"},
	"network2":    {"Manage Network Part 2", "4wY_3N_GG78"},
	"firewall1":   {"Manage Firewall Part 1", "MNS4_DNOsaU"},
	"firewall2":   {"Manage Firewall Part 2", "oqD-DnJYVic"},
	"rootpw":      {"Reset Root Password", "HK7OI3uboKg"},
	"chage":       {"Adjust Password Policies (chage)", "xUdW-I9VcwM"},
	"nfs":         {"NFS Server", "wnzttj5AS30"},
	"autofs":      {"Using AutoFS", "QmMVv4vI_5s"},
	"selinux1":    {"Manage SELinux Part 1", "SJGpjrb-IEI"},
	"selinux2":    {"Manage SELinux Part 2", "_KS_LLpN7eI"},
	"selinux3":    {"Manage SELinux Part 3", "jkMWh3JnfAI"},
	"targets":     {"systemd Targets", "BMGbyqkksSI"},
	"scripts1":    {"Shell Scripting Part 1", "K5P11y279LQ"},
	"scripts2":    {"Shell Scripting Part 2", "tqYpFbmhlAw"},
	"links":       {"Hard & Soft Links", "bJ4fkJ96dzw"},
	"debugshell":  {"systemd Debug Shell", "1w-008FDV1s"},
	"rpmrepo":     {"Host RPM repo with httpd", "K7mgEKGVUkg"},
	"hostname":    {"Hostname Resolution", "Q_uLVepByqA"},
	"remotehome":  {"Remote Home Directory", "0Q8QDWyioE8"},
	"override":    {"Override systemd services", "rxqUHGq6ah8"},
}

// printVideos lists the review videos that walk through the task's topic.
func printVideos(t *Task) bool {
	if len(t.Watch) == 0 {
		return false
	}
	for _, k := range t.Watch {
		v := videos[k]
		fmt.Printf("%s %s  https://youtu.be/%s\n", dim("Video:"), v[0], v[1])
	}
	return true
}

var domainOrder = []string{"tools", "users", "software", "scripts", "operate", "network", "storage", "fs", "deploy", "security"}

var allTasks = loadTasks()

func loadTasks() []*Task {
	entries, err := tasksFS.ReadDir("tasks")
	if err != nil {
		die("reading tasks: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	seen := map[string]bool{}
	var out []*Task
	for _, name := range names {
		b, _ := tasksFS.ReadFile("tasks/" + name)
		var list []*Task
		if err := yaml.Unmarshal(b, &list); err != nil {
			die("tasks/%s: %v", name, err)
		}
		for _, t := range list {
			if err := t.validate(); err != nil {
				die("tasks/%s: %v", name, err)
			}
			if seen[t.ID] {
				die("tasks/%s: duplicate task id %s", name, t.ID)
			}
			seen[t.ID] = true
			out = append(out, t)
		}
	}
	return out
}

func (t *Task) validate() error {
	if t.ID == "" || t.Title == "" || strings.TrimSpace(t.Text) == "" {
		return fmt.Errorf("task %q needs id, title and text", t.ID)
	}
	if _, ok := domainNames[t.Domain]; !ok {
		return fmt.Errorf("task %s: unknown domain %q", t.ID, t.Domain)
	}
	if t.Minutes <= 0 {
		t.Minutes = 8
	}
	if len(t.Nodes) == 0 {
		t.Nodes = []string{"node1"}
	}
	if len(t.Checks) == 0 {
		return fmt.Errorf("task %s has no checks", t.ID)
	}
	okNode := func(n string) bool { _, ok := nodeByName(n); return ok }
	for i := range t.Checks {
		c := &t.Checks[i]
		if c.Node == "" {
			c.Node = "node1"
		}
		if !okNode(c.Node) || c.Name == "" || strings.TrimSpace(c.Run) == "" {
			return fmt.Errorf("task %s: check %d is incomplete", t.ID, i+1)
		}
	}
	for _, m := range []map[string]string{t.Setup, t.Solve} {
		for n := range m {
			if !okNode(n) {
				return fmt.Errorf("task %s: unknown node %q", t.ID, n)
			}
		}
	}
	for _, n := range t.Nodes {
		if !okNode(n) {
			return fmt.Errorf("task %s: unknown node %q", t.ID, n)
		}
	}
	for _, k := range t.Watch {
		if _, ok := videos[k]; !ok {
			return fmt.Errorf("task %s: unknown video %q", t.ID, k)
		}
	}
	return nil
}

func taskByID(id string) *Task {
	for _, t := range allTasks {
		if t.ID == id {
			return t
		}
	}
	// allow a unique prefix
	var match *Task
	for _, t := range allTasks {
		if strings.HasPrefix(t.ID, id) {
			if match != nil {
				return nil
			}
			match = t
		}
	}
	return match
}

// fill replaces the per-attempt placeholders in a script or text.
func fill(s, nonce string) string {
	return strings.ReplaceAll(s, "@NONCE@", nonce)
}

// CheckResult is the outcome of one check.
type CheckResult struct {
	Node    string `json:"node"`
	Name    string `json:"name"`
	Pass    bool   `json:"pass"`
	Skipped bool   `json:"skipped,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// runChecks grades the task. With final false the node has not rebooted, so
// checks that only make sense after a reboot are skipped. down lists nodes
// that failed to come back: everything on them fails.
func runChecks(t *Task, nonce string, final bool, down map[string]string) []CheckResult {
	var out []CheckResult
	for _, c := range t.Checks {
		r := CheckResult{Node: c.Node, Name: c.Name}
		switch {
		case down[c.Node] != "":
			r.Detail = down[c.Node]
		case c.AfterReboot && !final:
			r.Skipped = true
		default:
			res, code, err := runOn(mustNode(c.Node), fill(c.Run, nonce), 90*time.Second)
			switch {
			case err != nil:
				r.Detail = err.Error()
			case code == 0:
				r.Pass = true
			default:
				r.Detail = lastLines(res, 6)
			}
		}
		out = append(out, r)
	}
	return out
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func allPass(rs []CheckResult) bool {
	for _, r := range rs {
		if !r.Pass {
			return false
		}
	}
	return len(rs) > 0
}

func printResults(rs []CheckResult, showNode bool) {
	for _, r := range rs {
		label := r.Name
		if showNode {
			label = r.Node + ": " + r.Name
		}
		switch {
		case r.Skipped:
			fmt.Printf("  %s %s %s\n", yellow("·"), label, dim("(checked after the reboot)"))
		case r.Pass:
			fmt.Printf("  %s %s\n", green("✓"), label)
		default:
			fmt.Printf("  %s %s\n", red("✗"), label)
			if r.Detail != "" {
				fmt.Println(dim(indent(r.Detail, "      ")))
			}
		}
	}
}
