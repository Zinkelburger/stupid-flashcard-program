package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// cmdSelftest proves the tasks themselves: on fresh nodes the checks must
// fail, and after running the reference solution (and the reboot) they must
// all pass. It is for whoever edits the task files.
func cmdSelftest(args []string) {
	requireBuilt()
	if s := loadSession(); s.Exam != nil || s.TaskID != "" {
		die("a task or exam is in progress; finish it first (selftest resets the nodes)")
	}
	var tasks []*Task
	for _, a := range args {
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
	if len(tasks) == 0 {
		tasks = allTasks
	}
	type outcome struct{ id, msg string }
	var bad, skipped []outcome
	start := time.Now()
	for i, t := range tasks {
		fmt.Printf("%s [%d/%d] %s\n", cyan("━━"), i+1, len(tasks), t.ID)
		problem := selftestOne(t)
		switch {
		case problem == "manual":
			skipped = append(skipped, outcome{t.ID, "needs the console; test by hand"})
			fmt.Println(yellow("  setup and starting state fine; the solution needs the console, not run"))
		case problem != "":
			bad = append(bad, outcome{t.ID, problem})
			fmt.Println(red("  FAIL: ") + problem)
		default:
			fmt.Println(green("  ok"))
		}
	}
	(&Session{Dirty: []string{"node1", "node2"}}).save()
	fmt.Printf("\n%d tasks in %s: %d ok, %d not auto-solved, %d broken\n", len(tasks), fmtDuration(time.Since(start)), len(tasks)-len(bad)-len(skipped), len(skipped), len(bad))
	for _, o := range bad {
		fmt.Printf("  %s %s: %s\n", red("✗"), o.id, strings.SplitN(o.msg, "\n", 2)[0])
	}
	if len(bad) > 0 {
		os.Exit(1)
	}
}

func selftestOne(t *Task) string {
	old := loadSession()
	if err := prepareNodes(append([]string{}, t.Nodes...), old.Dirty); err != nil {
		return err.Error()
	}
	s := &Session{Nonce: randomToken(5), Dirty: append([]string{}, t.Nodes...)}
	s.save()
	if err := runSetup(t, s.Nonce); err != nil {
		return err.Error()
	}
	if t.Manual {
		return "manual"
	}
	// Starting state: at least one check that does not need a reboot must fail.
	before := runChecks(t, s.Nonce, false, nil)
	graded, failing := 0, 0
	for _, r := range before {
		if !r.Skipped {
			graded++
			if !r.Pass {
				failing++
			}
		}
	}
	if graded > 0 && failing == 0 {
		return "every check already passes before the task is done"
	}
	var names []string
	for n := range t.Solve {
		names = append(names, n)
	}
	if len(names) == 0 {
		return "no solve script"
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		out, code, err := runOn(mustNode(name), "set -e\n"+fill(t.Solve[name], s.Nonce), 10*time.Minute)
		if err != nil {
			return fmt.Sprintf("solve on %s: %v", name, err)
		}
		if code != 0 {
			return fmt.Sprintf("solve on %s exited %d:\n%s", name, code, lastLines(out, 12))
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
	after := runChecks(t, s.Nonce, true, down)
	if !allPass(after) {
		var b strings.Builder
		b.WriteString("checks fail after the reference solution:")
		for _, r := range after {
			if !r.Pass {
				fmt.Fprintf(&b, "\n    ✗ %s: %s", r.Name, strings.ReplaceAll(r.Detail, "\n", " / "))
			}
		}
		return b.String()
	}
	return ""
}
