package main

import (
	"embed"
	"fmt"
	"regexp"
	"slices"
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
	When        string `yaml:"when"`         // only graded for these values, e.g. "mode=uuid|label"
	Why         string `yaml:"why"`          // coaching for whoever fails it: the concept, and where to look
}

// Attempt is a way of doing the task, for the selftest.
type Attempt struct {
	Name  string            `yaml:"name"`
	When  string            `yaml:"when"`
	Do    map[string]string `yaml:"do"`    // commands, per node
	Fails []string          `yaml:"fails"` // for a mistake: checks (part of the name) that must catch it
	Down  bool              `yaml:"down"`  // for a mistake: the node does not boot after it
}

// Task is one hands-on exercise.
type Task struct {
	ID       string            `yaml:"id"`
	Domain   string            `yaml:"domain"`
	Title    string            `yaml:"title"`
	Minutes  int               `yaml:"minutes"`
	Nodes    []string          `yaml:"nodes"`     // nodes returned to a clean state before the task
	Reboot   *bool             `yaml:"reboot"`    // reboot before grading (default true)
	Exam     *bool             `yaml:"exam"`      // may appear in a mock exam (default true)
	ExamWhen string            `yaml:"exam_when"` // only these values may appear in a mock exam
	Uses     []string          `yaml:"uses"`      // resources; two exam tasks may not share one
	Console  bool              `yaml:"console"`
	Late     bool              `yaml:"late"`   // in an exam, set up after the tasks that install packages
	Manual   bool              `yaml:"manual"` // selftest cannot solve it over ssh
	Vars     VarList           `yaml:"vars"`   // values that change with every attempt
	Text     string            `yaml:"text"`
	Setup    map[string]string `yaml:"setup"`
	Checks   []Check           `yaml:"checks"`
	Hints    []string          `yaml:"hints"`
	Solve    map[string]string `yaml:"solve"`   // working commands, per node
	Explain  string            `yaml:"explain"` // why, gotchas, where to look it up
	Extra    bool              `yaml:"extra"`   // beyond the published objectives
	Watch    []string          `yaml:"watch"`   // review videos that cover this (keys of videos)

	Also     []Attempt `yaml:"also"`     // other correct ways: the selftest proves the checks accept them
	Mistakes []Attempt `yaml:"mistakes"` // common mistakes: the selftest proves the checks catch them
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
	if len(pools) == 0 { // also tells Go to initialise pools before the tasks
		die("no name pools")
	}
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
	if strings.Contains(t.Title, "@") || strings.Contains(t.Title, "{{") {
		return fmt.Errorf("task %s: the title must not depend on vars", t.ID)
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
	okNode := func(n string) bool { // or a variable that holds one
		_, ok := nodeByName(n)
		return ok || placeholder.MatchString(n)
	}
	for i := range t.Checks {
		c := &t.Checks[i]
		if c.Node == "" {
			c.Node = "node1"
		}
		if !okNode(c.Node) || c.Name == "" || strings.TrimSpace(c.Run) == "" {
			return fmt.Errorf("task %s: check %d is incomplete", t.ID, i+1)
		}
	}
	scripts := []map[string]string{t.Setup, t.Solve}
	for _, a := range append(append([]Attempt{}, t.Also...), t.Mistakes...) {
		if a.Name == "" || len(a.Do) == 0 {
			return fmt.Errorf("task %s: every entry of also and mistakes needs name and do", t.ID)
		}
		scripts = append(scripts, a.Do)
	}
	for _, a := range t.Mistakes {
		if len(a.Fails) == 0 {
			return fmt.Errorf("task %s: mistake %q does not say which checks it fails", t.ID, a.Name)
		}
	}
	for _, m := range scripts {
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

// CheckResult is the outcome of one check.
type CheckResult struct {
	Node    string `json:"node"`
	Name    string `json:"name"`
	Pass    bool   `json:"pass"`
	Skipped bool   `json:"skipped,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Why     string `json:"why,omitempty"`
	Lost    bool   `json:"lost,omitempty"` // it passed before the reboot
	Down    bool   `json:"down,omitempty"` // the node did not come back
}

// runChecks grades the task. With final false the node has not rebooted, so
// checks that only make sense after a reboot are skipped. down lists nodes
// that failed to come back: everything on them fails.
func runChecks(t *Task, final bool, down map[string]string) []CheckResult {
	out := make([]CheckResult, len(t.Checks))
	for i := 0; i < len(t.Checks); {
		// Neighbouring checks on the same node share one connection.
		node := t.Checks[i].Node
		var batch []int
		for ; i < len(t.Checks) && t.Checks[i].Node == node; i++ {
			c := t.Checks[i]
			out[i] = CheckResult{Node: c.Node, Name: c.Name, Why: strings.TrimSpace(c.Why)}
			switch {
			case down[node] != "":
				out[i].Detail, out[i].Down = down[node], true
			case c.AfterReboot && !final:
				out[i].Skipped = true
			default:
				batch = append(batch, i)
			}
		}
		if len(batch) == 0 {
			continue
		}
		var scripts []string
		for _, k := range batch {
			scripts = append(scripts, t.Checks[k].Run)
		}
		results, err := runBatch(mustNode(node), scripts, checkTimeout)
		for n, k := range batch {
			r := &out[k]
			switch {
			case n >= len(results):
				r.Detail = "could not be checked"
				if err != nil {
					r.Detail = err.Error()
				}
			case results[n].code == 0:
				r.Pass = true
			case results[n].code == 124 && results[n].out == "":
				r.Detail = fmt.Sprintf("no answer within %s", checkTimeout)
			default:
				r.Detail = lastLines(shellPrefix.ReplaceAllString(results[n].out, ""), 6)
			}
		}
	}
	return out
}

// shellPrefix is noise from the check's own shell in front of a message that
// is useful ("bash: line 27: /root/x: No such file or directory").
var shellPrefix = regexp.MustCompile(`(?m)^bash: line \d+: `)

const checkTimeout = 90 * time.Second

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
	for _, r := range printDown(rs) {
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
			if r.Lost {
				fmt.Println(yellow("      It was right before the reboot: you changed the running system, not what it reads at boot."))
			}
		}
	}
}

// markLost notes which checks passed before the reboot and fail after it:
// the change was made, but not permanently.
func markLost(before, after []CheckResult) {
	for i := range after {
		if i < len(before) && before[i].Pass && !after[i].Pass {
			after[i].Lost = true
		}
	}
}

func failures(rs []CheckResult) (out []CheckResult) {
	for _, r := range rs {
		if !r.Pass && !r.Skipped {
			out = append(out, r)
		}
	}
	return out
}

// printDown says once, not under every check, that a node did not come back.
// It returns the results that are still worth printing.
func printDown(rs []CheckResult) []CheckResult {
	var rest []CheckResult
	names := map[string][]string{}
	detail := map[string]string{}
	for _, r := range rs {
		if !r.Down {
			rest = append(rest, r)
			continue
		}
		names[r.Node] = append(names[r.Node], r.Name)
		detail[r.Node] = r.Detail
	}
	for _, n := range allNodes {
		if len(names[n.Name]) == 0 {
			continue
		}
		fmt.Printf("%s %s\n", red("✗"), bold(detail[n.Name]))
		if !strings.Contains(detail[n.Name], "powered off") {
			fmt.Println("  Something it needs in order to start is wrong. Its console says what it waited for,")
			fmt.Println("  and repairing it there is part of the exam.")
		}
		fmt.Println(dim("  Not checked because of that: " + strings.Join(names[n.Name], "; ")))
		fmt.Println()
	}
	return rest
}

func anyDown(rs []CheckResult) bool {
	return slices.ContainsFunc(rs, func(r CheckResult) bool { return r.Down })
}

// printReport lists what is right and explains what is not.
func printReport(rs []CheckResult, showNode bool) {
	var right []CheckResult
	for _, r := range rs {
		if r.Pass {
			right = append(right, r)
		}
	}
	if len(right) > 0 {
		printResults(right, showNode)
		fmt.Println()
	}
	printWhy(rs)
}

// printWhy coaches on the failed checks: what each one is about and where to
// look, without the commands that fix it.
func printWhy(rs []CheckResult) {
	for _, r := range printDown(failures(rs)) {
		fmt.Printf("%s %s\n", red("✗"), bold(r.Name))
		if r.Detail != "" {
			fmt.Println(dim(indent(r.Detail, "    ")))
		}
		if r.Lost {
			fmt.Println(yellow("    It was right before the reboot: you changed the running system, not what it reads at boot."))
		}
		if r.Why != "" {
			fmt.Println(indent(r.Why, "  "))
		}
		fmt.Println()
	}
}
