package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const selftestUsage = `usage: rhcsa-lab selftest [-j N] [--seeds N] [--seed N] [--only solve|also|mistakes] [task|domain ...]
       rhcsa-lab selftest --exams N [-j N] [--seed N]

Proves the tasks, each case on fresh nodes:
  solve      the checks fail at the start, and pass after the solution and the reboot
  also       other correct ways of doing it pass too
  mistakes   common mistakes are caught by the checks that should catch them
--exams N draws N mock exams instead, does every task of each on the same nodes,
reboots and grades: tasks must not get in each other's way.
-j runs N pairs of VMs side by side (up to 4 GB of memory each). --seeds tries the
solution with that many sets of values.
`

// selftestCase is one run on fresh nodes.
type selftestCase struct {
	id   string
	seed uint64
	kind string // solve, also, mistake
	n    int    // which of the also or mistakes entries
}

func (c selftestCase) args() []string {
	return []string{"selftest-case", c.id, strconv.FormatUint(c.seed, 10), c.kind, strconv.Itoa(c.n)}
}

// seeded returns the task with the values of a seed.
func seeded(raw *Task, seed uint64) (*Task, error) {
	vars, err := raw.Vars.draw(newRand(seed), taken{})
	if err != nil {
		return nil, fmt.Errorf("task %s: %v", raw.ID, err)
	}
	return raw.with(vars, fmt.Sprintf("n%09x", seed))
}

// cmdSelftest proves the tasks themselves, for whoever edits the task files.
// It runs in scratch labs of its own next to yours, so a task you have open
// is not touched.
func cmdSelftest(args []string) {
	requireBuilt()
	jobs, seeds, exams, firstSeed, only := 2, 1, 0, uint64(1), ""
	var names []string
	for i := 0; i < len(args); i++ {
		value := func() string {
			if i++; i >= len(args) {
				fmt.Fprint(os.Stderr, selftestUsage)
				os.Exit(2)
			}
			return args[i]
		}
		number := func() int {
			n, err := strconv.Atoi(value())
			if err != nil || n < 1 {
				die("%s needs a positive number", args[i-1])
			}
			return n
		}
		switch args[i] {
		case "-h", "--help":
			fmt.Print(selftestUsage)
			return
		case "-j":
			jobs = number()
		case "--seeds":
			seeds = number()
		case "--exams":
			exams = number()
		case "--seed":
			firstSeed = uint64(number())
		case "--only":
			if only = value(); only != "solve" && only != "also" && only != "mistakes" {
				die("--only takes solve, also or mistakes")
			}
		default:
			names = append(names, args[i])
		}
	}
	var tasks []*Task
	for _, a := range names {
		found := false
		for _, t := range allTasks {
			if t.ID == a || t.Domain == a {
				tasks = append(tasks, t)
				found = true
			}
		}
		if !found {
			die("no task or domain %q", a)
		}
	}
	if len(names) == 0 {
		tasks = allTasks
	}

	var cases []selftestCase
	for k := 0; k < exams; k++ {
		cases = append(cases, selftestCase{"exam", firstSeed + uint64(k), "exam", 0})
	}
	if exams > 0 {
		tasks = nil
	}
	for _, raw := range tasks {
		for k := 0; k < seeds; k++ {
			seed := firstSeed + uint64(k)
			if only == "" || only == "solve" {
				cases = append(cases, selftestCase{raw.ID, seed, "solve", 0})
			}
		}
		// The first seed for which an entry's `when` holds.
		add := func(kind string, count func(*Task) []string, all []Attempt) {
			for _, a := range all {
				done := false
				for seed := firstSeed; seed < firstSeed+200 && !done; seed++ {
					t, err := seeded(raw, seed)
					if err != nil {
						die("%v", err)
					}
					vars, _ := raw.Vars.draw(newRand(seed), taken{})
					vars["NONCE"] = fmt.Sprintf("n%09x", seed)
					if !applies(a.When, vars) {
						continue
					}
					name, _ := render(a.Name, vars)
					for n, have := range count(t) {
						if have == name {
							cases = append(cases, selftestCase{raw.ID, seed, kind, n})
							done = true
							break
						}
					}
				}
				if !done {
					die("task %s: %s %q never applies", raw.ID, kind, a.Name)
				}
			}
		}
		list := func(as []Attempt) (out []string) {
			for _, a := range as {
				out = append(out, a.Name)
			}
			return out
		}
		if only == "" || only == "also" {
			add("also", func(t *Task) []string { return list(t.Also) }, raw.Also)
		}
		if only == "" || only == "mistakes" {
			add("mistake", func(t *Task) []string { return list(t.Mistakes) }, raw.Mistakes)
		}
	}

	self, err := os.Executable()
	if err != nil {
		die("%v", err)
	}
	jobs = min(jobs, len(cases))
	for _, n := range allNodes { // the scratch labs share the saved nodes
		if !warmReady(n) {
			env, home := scratchLab(0)
			prep := exec.Command(self, "reset")
			prep.Env, prep.Stdout, prep.Stderr = env, os.Stdout, os.Stderr
			err := prep.Run()
			down := exec.Command(self, "down")
			down.Env = env
			down.Run()
			os.RemoveAll(home)
			if err != nil {
				die("saving the clean nodes: %v", err)
			}
			break
		}
	}
	if exams > 0 {
		fmt.Printf("%d mock exams on %d pairs of VMs\n", exams, jobs)
	} else {
		fmt.Printf("%d cases of %d tasks on %d pairs of VMs\n", len(cases), len(tasks), jobs)
	}
	start := time.Now()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		fmt.Println("\nInterrupted: stopping the scratch VMs...")
		for w := 1; w <= jobs; w++ {
			env, home := scratchLab(w)
			down := exec.Command(self, "down")
			down.Env = env
			down.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			down.Run()
			os.RemoveAll(home)
		}
		os.Exit(130)
	}()
	queue := make(chan selftestCase)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var bad []string
	manual, count := 0, 0
	for w := 1; w <= jobs; w++ {
		env, home := scratchLab(w)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range queue {
				began := time.Now()
				cmd := exec.Command(self, c.args()...)
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				text := strings.TrimSpace(string(out))
				mu.Lock()
				count++
				label := fmt.Sprintf("[%d/%d] %s seed %d %s", count, len(cases), c.id, c.seed, c.kind)
				first, rest, _ := strings.Cut(text, "\n")
				if c.kind == "also" || c.kind == "mistake" {
					label += " " + first
					text = rest
				}
				switch {
				case err != nil:
					bad = append(bad, label)
					fmt.Printf("%s %s %s\n%s\n", red("✗"), label, dim(fmtDuration(time.Since(began))), indent(text, "    "))
				case strings.HasSuffix(text, "manual"):
					manual++
					fmt.Printf("%s %s: starting state fine; needs the console, test by hand\n", yellow("·"), label)
				default:
					fmt.Printf("%s %s %s\n", green("✓"), label, dim(fmtDuration(time.Since(began))))
					if i := strings.Index(text, "exit status"); i >= 0 && c.kind == "mistake" {
						fmt.Println(dim(indent(text[i:], "    ")))
					}
				}
				mu.Unlock()
			}
			down := exec.Command(self, "down")
			down.Env = env
			down.Run()
			os.RemoveAll(home)
		}()
	}
	for _, c := range cases {
		queue <- c
	}
	close(queue)
	wg.Wait()
	os.Remove(filepath.Join(labHome(), "st"))
	fmt.Printf("\n%d cases in %s: %d ok, %d for the console, %d broken\n", len(cases), fmtDuration(time.Since(start)), len(cases)-len(bad)-manual, manual, len(bad))
	for _, b := range bad {
		fmt.Printf("  %s %s\n", red("✗"), b)
	}
	if len(bad) > 0 {
		os.Exit(1)
	}
}

// scratchLab sets up lab number w for the selftest: its own disks, session
// and ports, on the same base images. The path stays short because Unix
// sockets live in it.
func scratchLab(w int) (env []string, home string) {
	home = filepath.Join(labHome(), "st", strconv.Itoa(w))
	os.MkdirAll(warmDir(), 0o755)
	if err := os.MkdirAll(home, 0o755); err != nil {
		die("%v", err)
	}
	for _, d := range []string{"base", "images", "keys", "warm"} {
		if err := os.Symlink(filepath.Join(labHome(), d), filepath.Join(home, d)); err != nil && !os.IsExist(err) {
			die("%v", err)
		}
	}
	env = append(os.Environ(), "RHCSA_LAB_HOME="+home, fmt.Sprintf("RHCSA_LAB_PORTBASE=%d", portBase()+50*w), "NO_COLOR=1")
	return env, home
}

// cmdSelftestCase runs one case in the lab it is started in.
func cmdSelftestCase(args []string) {
	if len(args) != 4 {
		die("selftest-case is for the selftest's own use")
	}
	seed, _ := strconv.ParseUint(args[1], 10, 64)
	if args[2] == "exam" {
		if problem := runExamCase(seed); problem != "" {
			fmt.Println(problem)
			os.Exit(1)
		}
		return
	}
	raw := taskByID(args[0])
	n, _ := strconv.Atoi(args[3])
	t, err := seeded(raw, seed)
	if err != nil {
		die("%v", err)
	}
	do := t.Solve
	var mistake *Attempt
	switch args[2] {
	case "also":
		do = t.Also[n].Do
		fmt.Printf("%q\n", t.Also[n].Name)
	case "mistake":
		mistake = &t.Mistakes[n]
		do = mistake.Do
		fmt.Printf("%q\n", mistake.Name)
	}
	if problem := runCase(t, do, mistake); problem != "" {
		if problem == "manual" {
			fmt.Println("manual")
			return
		}
		vars, _ := raw.Vars.draw(newRand(seed), taken{})
		fmt.Printf("%s\nvalues: %s\n", problem, fmtVars(vars))
		os.Exit(1)
	}
}

// runCase does the task one way on fresh nodes and says what is wrong with
// the outcome. mistake is nil for ways that have to pass.
func runCase(t *Task, do map[string]string, mistake *Attempt) string {
	s := &Session{Dirty: []string{"node1", "node2"}}
	s.save()
	if err := prepareNodes([]string{"node1", "node2"}, nil); err != nil {
		return err.Error()
	}
	if err := runSetup(t); err != nil {
		return err.Error()
	}
	if t.Manual {
		return "manual"
	}
	// Starting state: at least one check that does not need a reboot must fail.
	before := runChecks(t, false, nil)
	graded := 0
	for _, r := range before {
		if !r.Skipped {
			graded++
		}
	}
	if graded > 0 && len(failures(before)) == 0 {
		return "every check already passes before the task is done"
	}
	var names []string
	for n := range do {
		names = append(names, n)
	}
	if len(names) == 0 {
		return "no commands to run"
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		script := do[name]
		if mistake == nil {
			script = "set -e\n" + script
		}
		out, code, err := runOn(mustNode(name), script, 10*time.Minute)
		if err != nil {
			return fmt.Sprintf("on %s: %v", name, err)
		}
		if code != 0 && mistake != nil {
			// Often part of the mistake, but it can also mean that the
			// script is broken and "caught" for the wrong reason.
			fmt.Printf("exit status %d on %s: %s\n", code, name, lastLines(out, 2))
		}
		if code != 0 && mistake == nil {
			return fmt.Sprintf("the commands on %s exited %d:\n%s", name, code, lastLines(out, 12))
		}
	}
	down := map[string]string{}
	if t.NeedsReboot() {
		for _, name := range t.Nodes {
			if err := rebootNode(mustNode(name)); err != nil {
				down[name] = err.Error()
			}
		}
	}
	after := runChecks(t, true, down)
	var b strings.Builder
	for _, r := range failures(after) {
		fmt.Fprintf(&b, "\n    ✗ %s: %s", r.Name, strings.ReplaceAll(r.Detail, "\n", " / "))
	}
	if mistake == nil {
		if !allPass(after) {
			return "checks fail although the task was done:" + b.String()
		}
		return ""
	}
	if len(down) > 0 && !mistake.Down {
		return "a node did not come back, which hides whether the checks catch it:" + b.String()
	}
	for _, want := range mistake.Fails {
		caught := false
		for _, r := range failures(after) {
			caught = caught || strings.Contains(r.Name, want)
		}
		if !caught {
			return fmt.Sprintf("the check %q does not catch it. Failing:%s", want, b.String())
		}
	}
	return ""
}

// runExamCase does every task of a mock exam on the same nodes and says
// which ones do not pass then.
func runExamCase(seed uint64) string {
	tasks, e, err := pickExam(newRand(seed), &Progress{})
	if err != nil {
		return err.Error()
	}
	(&Session{Dirty: []string{"node1", "node2"}}).save()
	if err := examSetup(tasks); err != nil {
		return err.Error()
	}
	var b strings.Builder
	// A learner would get the repositories back before anything else.
	order := append([]*Task{}, tasks...)
	sort.SliceStable(order, func(i, j int) bool { return order[i].Late && !order[j].Late })
	for _, t := range order {
		if t.Manual {
			continue
		}
		if rs := runChecks(t, false, nil); len(failures(rs)) == 0 {
			fmt.Fprintf(&b, "\n  %s: every check passes before it is done", t.ID)
		}
		for _, name := range []string{"node2", "node1"} {
			if t.Solve[name] == "" {
				continue
			}
			out, code, err := runOn(mustNode(name), "set -e\n"+t.Solve[name], 10*time.Minute)
			if err != nil || code != 0 {
				fmt.Fprintf(&b, "\n  %s: the solution on %s fails (%d, %v): %s", t.ID, name, code, err, lastLines(out, 5))
			}
		}
	}
	down := map[string]string{}
	if err := forNodes([]string{"node1", "node2"}, func(n Node) error { return rebootNode(n) }); err != nil {
		return "after the reboot: " + err.Error() + b.String()
	}
	for _, t := range tasks {
		if t.Manual {
			continue
		}
		for _, r := range failures(runChecks(t, true, down)) {
			fmt.Fprintf(&b, "\n  %s: ✗ %s: %s\n      values: %s", t.ID, r.Name, strings.ReplaceAll(r.Detail, "\n", " / "), fmtVars(e.Vars[t.ID]))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "tasks: " + strings.Join(e.IDs, " ") + b.String()
}
