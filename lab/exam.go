package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ExamState is a mock exam in progress.
type ExamState struct {
	IDs     []string                     `json:"ids"`
	Nonces  map[string]string            `json:"nonces"`
	Vars    map[string]map[string]string `json:"vars"`
	Started time.Time                    `json:"started"`
	Minutes int                          `json:"minutes"`
}

// tasks returns the exam's tasks with their values filled in.
func (e *ExamState) tasks() ([]*Task, error) {
	var out []*Task
	for _, id := range e.IDs {
		raw := taskByID(id)
		if raw == nil || raw.ID != id || !raw.current(e.Vars[id]) {
			return nil, fmt.Errorf("task %s has changed since this exam was drawn", id)
		}
		t, err := raw.with(e.Vars[id], e.Nonces[id])
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func (e *ExamState) mustTasks() []*Task {
	tasks, err := e.tasks()
	if err != nil {
		die("%v. Drop it with `rhcsa-lab exam abort` and start another.", err)
	}
	return tasks
}

// lastExam is a finished exam, kept so it can be reviewed.
type lastExam struct {
	Exam    *ExamState      `json:"exam"`
	Results [][]CheckResult `json:"results"`
}

func lastExamPath() string { return filepath.Join(labHome(), "last-exam.json") }

// How many tasks a mock exam takes from each domain.
var examQuota = map[string]int{
	"tools": 2, "users": 2, "software": 1, "scripts": 1, "operate": 3,
	"network": 2, "storage": 2, "fs": 2, "deploy": 2, "security": 3,
}

// pickExam draws a task set that covers every domain and whose tasks do not
// fight over the same disk, service or user name. Tasks of the previous exam
// come last, so two exams in a row differ as much as they can.
func pickExam(rng *rand.Rand, p *Progress) ([]*Task, *ExamState, error) {
	e := &ExamState{Nonces: map[string]string{}, Vars: map[string]map[string]string{}}
	recent := map[string]bool{}
	if k := len(p.Exams); k > 0 {
		for _, id := range p.Exams[k-1].IDs {
			recent[id] = true
		}
	}
	busy := map[string]bool{}
	used := taken{}
	var picked []*Task
	take := func(raw *Task) (bool, error) {
		mine := taken{}
		var vars map[string]string
		for try := 0; ; try++ {
			clear(mine)
			for k := range used {
				mine[k] = true
			}
			var err error
			if vars, err = raw.Vars.draw(rng, mine); err != nil {
				return false, fmt.Errorf("task %s: %v", raw.ID, err)
			}
			if applies(raw.ExamWhen, vars) {
				break
			}
			if try == 200 {
				return false, fmt.Errorf("task %s: exam_when %q never applies", raw.ID, raw.ExamWhen)
			}
		}
		nonce := randomToken(5)
		t, err := raw.with(vars, nonce)
		if err != nil {
			return false, err
		}
		for _, u := range t.Uses {
			if busy[u] {
				return false, nil
			}
		}
		for _, u := range t.Uses {
			busy[u] = true
		}
		used = mine
		e.Vars[t.ID], e.Nonces[t.ID] = vars, nonce
		picked = append(picked, t)
		return true, nil
	}
	for _, d := range domainOrder {
		var pool []*Task
		for _, t := range allTasks {
			if t.Domain == d && t.InExam() && !t.Extra {
				pool = append(pool, t)
			}
		}
		rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
		// A console task first (an exam always has the root password
		// reset), then what the last exam did not have.
		rank := func(t *Task) int {
			switch {
			case t.Console:
				return 0
			case !recent[t.ID]:
				return 1
			}
			return 2
		}
		sort.SliceStable(pool, func(i, j int) bool { return rank(pool[i]) < rank(pool[j]) })
		n := 0
		for _, t := range pool {
			if n >= examQuota[d] {
				break
			}
			ok, err := take(t)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				n++
			}
		}
	}
	// Console tasks lead, as on the exam: you cannot work on the node until
	// you are in.
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].Console && !picked[j].Console })
	total := 0
	for _, t := range picked {
		e.IDs = append(e.IDs, t.ID)
		total += t.Minutes
	}
	// The time limit is the sum of the task budgets.
	e.Minutes = min((total+4)/5*5, 180)
	return picked, e, nil
}

func examFile() string { return filepath.Join(labHome(), "exam.txt") }

func examText(e *ExamState) string {
	var b strings.Builder
	left := time.Until(e.Started.Add(time.Duration(e.Minutes) * time.Minute))
	fmt.Fprintf(&b, "MOCK EXAM: %d tasks, %d minutes. Pass mark 210/300.\n", len(e.IDs), e.Minutes)
	if left > 0 {
		fmt.Fprintf(&b, "Time left: %s\n", fmtDuration(left))
	} else {
		fmt.Fprintf(&b, "Time is up (%s over). Submit with `rhcsa-lab exam submit`.\n", fmtDuration(-left))
	}
	b.WriteString("Both nodes are rebooted before grading. No hints. Man pages are allowed.\n")
	b.WriteString("Everything has to hold at the end: where two tasks touch the same thing, do both.\n")
	b.WriteString("node1 = 172.25.250.10, node2 = 172.25.250.11. Leave eth0 alone.\n")
	for i, t := range e.mustTasks() {
		b.WriteString("\n" + examTaskText(i, t))
	}
	return b.String()
}

func examTaskText(i int, t *Task) string {
	return fmt.Sprintf("── Task %d: %s (about %d min) ──\n%s\n", i+1, t.Title, t.Minutes, strings.TrimRight(t.Text, "\n"))
}

// examNumber reads a task number of an exam from the command line.
func examNumber(arg string, n int) int {
	k, err := strconv.Atoi(arg)
	if err != nil || k < 1 || k > n {
		die("%q is not a task number (1 to %d)", arg, n)
	}
	return k - 1
}

func cmdExam(args []string) {
	requireBuilt()
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	s := loadSession()
	switch sub {
	case "", "show", "status":
		if s.Exam == nil {
			fmt.Println("A mock exam: about 20 tasks across every domain on fresh nodes, a time limit,")
			fmt.Println("no hints, graded after both nodes reboot. Start one with `rhcsa-lab exam start`.")
			if fileExists(lastExamPath()) {
				fmt.Println("`rhcsa-lab exam review` goes over the last one.")
			}
			return
		}
		fmt.Print(examText(s.Exam))
		fmt.Println()
		fmt.Println(dim("Work with `rhcsa-lab ssh node1` and `rhcsa-lab console node1`. Grade with `rhcsa-lab exam submit`."))
	case "task":
		if s.Exam == nil {
			die("no mock exam in progress")
		}
		if len(args) != 2 {
			die("usage: rhcsa-lab exam task <number>")
		}
		tasks := s.Exam.mustTasks()
		i := examNumber(args[1], len(tasks))
		fmt.Print(examTaskText(i, tasks[i]))
	case "start":
		if s.Exam != nil {
			die("a mock exam is already in progress (`rhcsa-lab exam abort` drops it)")
		}
		seed, _ := seedFlag(args[1:])
		examStart(s, seed)
	case "review":
		examReview(args[1:])
	case "submit":
		if s.Exam == nil {
			die("no mock exam in progress")
		}
		if onTerminal() {
			left := time.Until(s.Exam.Started.Add(time.Duration(s.Exam.Minutes) * time.Minute))
			if left > 0 {
				fmt.Printf("%s left. Submitting ends the exam.\n", fmtDuration(left))
			}
			if ans, _ := prompt("Reboot both nodes and grade? [y/N] "); !strings.HasPrefix(strings.ToLower(ans), "y") {
				return
			}
		}
		examSubmit(s)
	case "abort":
		if s.Exam == nil {
			die("no mock exam in progress")
		}
		(&Session{Dirty: []string{"node1", "node2"}}).replace()
		os.Remove(examFile())
		fmt.Println("Mock exam dropped. Nothing was recorded.")
	default:
		die("usage: rhcsa-lab exam [start|task <n>|submit|abort|review [n]]")
	}
}

func examStart(old *Session, seed *uint64) {
	if old.TaskID != "" {
		ans, _ := prompt(fmt.Sprintf("The task in progress (%s) will be dropped. Start the exam? [y/N] ", old.TaskID))
		if !strings.HasPrefix(strings.ToLower(ans), "y") {
			return
		}
	}
	rng := newRand(rand.Uint64())
	p := loadProgress()
	if seed != nil {
		rng, p = newRand(*seed), &Progress{} // the same exam every time
	}
	tasks, e, err := pickExam(rng, p)
	if err != nil {
		die("%v", err)
	}
	if len(tasks) == 0 {
		die("no tasks to build an exam from")
	}
	defer lockLab()()
	if !old.refresh() {
		die("%v", errChanged)
	}
	fmt.Printf("Preparing a mock exam with %d tasks...\n", len(tasks))
	s := &Session{Dirty: []string{"node1", "node2"}}
	s.replace()
	if err := examSetup(tasks); err != nil {
		die("%v", err)
	}
	e.Started = time.Now()
	s.Exam = e
	s.replace()
	text := examText(e)
	os.WriteFile(examFile(), []byte(text), 0o644)
	fmt.Println()
	fmt.Print(text)
	fmt.Println()
	fmt.Println(dim("The tasks are also in " + examFile() + " and `rhcsa-lab exam` prints them again."))
	fmt.Println(dim("Work with `rhcsa-lab ssh node1` and `rhcsa-lab console node1`. Grade with `rhcsa-lab exam submit`."))
}

// examSetup puts fresh nodes into the starting state of all the tasks.
func examSetup(tasks []*Task) error {
	// Ordinary tasks first, then the ones that take the package repositories
	// away, then console tasks, which lock you out of ssh.
	stage := func(t *Task) int {
		switch {
		case t.Console:
			return 2
		case t.Late:
			return 1
		}
		return 0
	}
	order := slices.Clone(tasks)
	sort.SliceStable(order, func(i, j int) bool { return stage(order[i]) < stage(order[j]) })
	return prepare(order)
}

func examSubmit(s *Session) {
	defer lockLab()()
	if !s.refresh() {
		die("%v", errChanged)
	}
	e := s.Exam
	tasks := e.mustTasks()
	took := time.Since(e.Started)
	info("looking at both nodes before the reboot...")
	before := make([][]CheckResult, len(tasks))
	unreachable := map[string]string{}
	for _, n := range allNodes {
		// Stopped with `rhcsa-lab down`, or still coming back from the
		// learner's own reboot: neither is a wrong answer.
		if !isRunning(n) {
			info("%s is powered off: starting it...", n.Name)
		}
		err := ensureUp(n)
		if err == nil {
			err = waitUp(n, 3*time.Minute)
		}
		if err != nil {
			unreachable[n.Name] = err.Error()
		}
	}
	for i, t := range tasks {
		before[i] = runChecks(t, false, unreachable)
	}
	info("rebooting both nodes...")
	down := map[string]string{}
	type res struct {
		name string
		err  error
	}
	ch := make(chan res, len(allNodes))
	for _, n := range allNodes {
		go func() { ch <- res{n.Name, rebootNode(n)} }()
	}
	for range allNodes {
		if r := <-ch; r.err != nil {
			down[r.name] = r.err.Error()
		}
	}
	for name, msg := range down {
		fmt.Println(red(fmt.Sprintf("%s: %s. Every task on it scores zero.", name, msg)))
	}
	p := loadProgress()
	passed := 0
	partial := 0.0
	var failed []string
	last := lastExam{Exam: e}
	type tally struct{ passed, total int }
	domains := map[string]*tally{}
	fmt.Println()
	for i, t := range tasks {
		rs := runChecks(t, true, down)
		if len(down) == 0 {
			markLost(before[i], rs)
		}
		last.Results = append(last.Results, rs)
		partial += float64(len(rs)-len(failures(rs))) / float64(len(rs))
		d := domains[t.Domain]
		if d == nil {
			d = &tally{}
			domains[t.Domain] = d
		}
		d.total++
		mark := red("✗")
		if allPass(rs) {
			mark = green("✓")
			passed++
			d.passed++
			p.record(t.ID, gradeGood, 0)
		} else {
			failed = append(failed, t.ID)
			p.record(t.ID, gradeAgain, 0)
		}
		p.Seen[t.ID] = e.Vars[t.ID]
		fmt.Printf("%s Task %d: %s %s\n", mark, i+1, t.Title, dim("("+t.ID+")"))
		for _, r := range failures(rs) {
			fmt.Printf("    %s %s\n", red("✗"), r.Name)
			if r.Detail != "" && down[r.Node] == "" {
				fmt.Println(dim(indent(r.Detail, "        ")))
			}
			if r.Lost {
				fmt.Println(yellow("        It was right before the reboot, so it was not made permanent."))
			}
		}
	}
	rec := ExamRecord{When: time.Now(), Score: passed * 300 / len(tasks), Passed: passed, Total: len(tasks),
		Minutes: int(took.Minutes()), Failed: failed, IDs: e.IDs, Partial: int(partial * 300 / float64(len(tasks))),
		Over: took > time.Duration(e.Minutes)*time.Minute}
	p.Exams = append(p.Exams, rec)
	p.save()
	if err := writeJSON(lastExamPath(), last); err != nil {
		fmt.Println(yellow("The exam cannot be reviewed later: " + err.Error()))
	}
	(&Session{Dirty: []string{"node1", "node2"}}).replace()
	os.Remove(examFile())
	fmt.Println()
	fmt.Println("By objective:")
	for _, d := range domainOrder {
		if c := domains[d]; c != nil {
			fmt.Printf("  %-22s %d of %d\n", domainNames[d], c.passed, c.total)
		}
	}
	fmt.Println()
	verdict := red("FAIL")
	if rec.pass() {
		verdict = green("PASS")
	}
	fmt.Printf("%s  %d/300 (%d of %d tasks) in %s, limit %d min.\n", verdict, rec.Score, passed, len(tasks), fmtDuration(took), e.Minutes)
	if rec.Over {
		fmt.Println(yellow(fmt.Sprintf("You went %s over the time limit, so it does not count as a pass. On the exam the clock just stops.", fmtDuration(took-time.Duration(e.Minutes)*time.Minute))))
	}
	fmt.Println(dim(fmt.Sprintf("A task counts only when every check passes. With credit for parts of tasks it would be %d/300;", rec.Partial)))
	fmt.Println(dim("Red Hat does not publish how it scores, so aim for the strict number."))
	if len(failed) > 0 {
		fmt.Printf("`rhcsa-lab exam review` explains the %d failed tasks, `exam review <n>` one of them with its solution.\n", len(failed))
		fmt.Println("They are scheduled for practice too: run `rhcsa-lab`.")
	}
}

// examReview goes over the last finished exam: what failed and why, or one
// task in full with its solution.
func examReview(args []string) {
	var last lastExam
	if readJSON(lastExamPath(), &last) != nil || last.Exam == nil {
		die("no finished mock exam to review")
	}
	tasks, err := last.Exam.tasks()
	if err != nil {
		die("%v, so it cannot be reviewed any more", err)
	}
	if len(tasks) != len(last.Results) {
		die("the saved exam is damaged: %s", lastExamPath())
	}
	if len(args) > 0 {
		i := examNumber(args[0], len(tasks))
		t := tasks[i]
		fmt.Println(examTaskText(i, t))
		printReport(last.Results[i], len(t.CheckNodes()) > 1)
		printSolution(t)
		return
	}
	var lost []string // tasks that only failed because their node was down
	for i, t := range tasks {
		bad := failures(last.Results[i])
		if len(bad) == 0 {
			continue
		}
		if !slices.ContainsFunc(bad, func(r CheckResult) bool { return !r.Down }) {
			if lost = append(lost, strconv.Itoa(i+1)); len(lost) > 1 {
				continue
			}
		}
		fmt.Printf("%s\n\n", cyan(fmt.Sprintf("━━ Task %d: %s (%s) ━━", i+1, t.Title, t.ID)))
		printWhy(last.Results[i])
	}
	if len(lost) > 1 {
		fmt.Printf("A node that did not come back also cost you tasks %s.\n\n", strings.Join(lost[1:], ", "))
	}
	fmt.Println(dim("`rhcsa-lab exam review <n>` shows a task again with its solution."))
}
