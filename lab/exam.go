package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ExamState is a mock exam in progress.
type ExamState struct {
	IDs     []string          `json:"ids"`
	Nonces  map[string]string `json:"nonces"`
	Started time.Time         `json:"started"`
	Minutes int               `json:"minutes"`
}

// How many tasks a mock exam takes from each domain.
var examQuota = map[string]int{
	"tools": 2, "users": 2, "software": 1, "scripts": 1, "operate": 3,
	"network": 2, "storage": 2, "fs": 2, "deploy": 2, "security": 3,
}

// pickExam draws a task set that covers every domain and whose tasks do not
// fight over the same disk, service or user.
func pickExam() []*Task {
	used := map[string]bool{}
	var picked []*Task
	take := func(t *Task) bool {
		for _, u := range t.Uses {
			if used[u] {
				return false
			}
		}
		for _, u := range t.Uses {
			used[u] = true
		}
		picked = append(picked, t)
		return true
	}
	for _, d := range domainOrder {
		var pool []*Task
		for _, t := range allTasks {
			if t.Domain == d && t.InExam() && !t.Extra {
				pool = append(pool, t)
			}
		}
		rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
		// Console tasks first: an exam always has the root password reset.
		for i, t := range pool {
			if t.Console {
				pool[0], pool[i] = pool[i], pool[0]
				break
			}
		}
		n := 0
		for _, t := range pool {
			if n >= examQuota[d] {
				break
			}
			if take(t) {
				n++
			}
		}
	}
	// Console tasks lead, as on the exam: you cannot work on the node until
	// you are in.
	var first, rest []*Task
	for _, t := range picked {
		if t.Console {
			first = append(first, t)
		} else {
			rest = append(rest, t)
		}
	}
	return append(first, rest...)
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
	b.WriteString("node1 = 172.25.250.10, node2 = 172.25.250.11. Leave eth0 alone.\n")
	for i, id := range e.IDs {
		t := taskByID(id)
		if t == nil {
			continue
		}
		fmt.Fprintf(&b, "\n── Task %d: %s ──\n%s\n", i+1, t.Title, strings.TrimRight(fill(t.Text, e.Nonces[id]), "\n"))
	}
	return b.String()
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
			return
		}
		fmt.Print(examText(s.Exam))
		fmt.Println()
		fmt.Println(dim("Work with `rhcsa-lab ssh node1` and `rhcsa-lab console node1`. Grade with `rhcsa-lab exam submit`."))
	case "start":
		if s.Exam != nil {
			die("a mock exam is already in progress (`rhcsa-lab exam abort` drops it)")
		}
		examStart(s)
	case "submit":
		if s.Exam == nil {
			die("no mock exam in progress")
		}
		examSubmit(s)
	case "abort":
		if s.Exam == nil {
			die("no mock exam in progress")
		}
		(&Session{Dirty: []string{"node1", "node2"}}).save()
		os.Remove(examFile())
		fmt.Println("Mock exam dropped. Nothing was recorded.")
	default:
		die("usage: rhcsa-lab exam [start|submit|abort]")
	}
}

func examStart(old *Session) {
	tasks := pickExam()
	if len(tasks) == 0 {
		die("no tasks to build an exam from")
	}
	e := &ExamState{Nonces: map[string]string{}}
	total := 0
	for _, t := range tasks {
		e.IDs = append(e.IDs, t.ID)
		e.Nonces[t.ID] = randomToken(5)
		total += t.Minutes
	}
	// The time limit is the sum of the task budgets.
	e.Minutes = (total + 4) / 5 * 5
	if e.Minutes > 180 {
		e.Minutes = 180
	}
	fmt.Printf("Preparing a mock exam with %d tasks...\n", len(tasks))
	if err := prepareNodes([]string{"node1", "node2"}, nil); err != nil {
		die("%v", err)
	}
	s := &Session{Dirty: []string{"node1", "node2"}}
	s.save()
	// Setup order: ordinary tasks, then the ones that take the package
	// repositories away, then console tasks, which lock you out of ssh.
	stage := func(t *Task) int {
		switch {
		case t.Console:
			return 2
		case t.Late:
			return 1
		}
		return 0
	}
	for pass := 0; pass < 3; pass++ {
		for _, t := range tasks {
			if stage(t) != pass {
				continue
			}
			if err := runSetup(t, e.Nonces[t.ID]); err != nil {
				die("task %s: %v", t.ID, err)
			}
		}
	}
	e.Started = time.Now()
	s.Exam = e
	s.save()
	text := examText(e)
	os.WriteFile(examFile(), []byte(text), 0o644)
	fmt.Println()
	fmt.Print(text)
	fmt.Println()
	fmt.Println(dim("The tasks are also in " + examFile() + " and `rhcsa-lab exam` prints them again."))
	fmt.Println(dim("Work with `rhcsa-lab ssh node1` and `rhcsa-lab console node1`. Grade with `rhcsa-lab exam submit`."))
}

func examSubmit(s *Session) {
	e := s.Exam
	took := time.Since(e.Started)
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
	var failed []string
	fmt.Println()
	for i, id := range e.IDs {
		t := taskByID(id)
		if t == nil {
			continue
		}
		rs := runChecks(t, e.Nonces[id], true, down)
		ok := allPass(rs)
		mark := red("✗")
		if ok {
			mark = green("✓")
			passed++
			p.record(id, gradeGood, 0)
		} else {
			failed = append(failed, id)
			p.record(id, gradeAgain, 0)
		}
		fmt.Printf("%s Task %d: %s %s\n", mark, i+1, t.Title, dim("("+id+")"))
		if !ok {
			for _, r := range rs {
				if !r.Pass {
					fmt.Printf("    %s %s\n", red("✗"), r.Name)
					if r.Detail != "" && down[r.Node] == "" {
						fmt.Println(dim(indent(r.Detail, "        ")))
					}
				}
			}
		}
	}
	score := passed * 300 / len(e.IDs)
	p.Exams = append(p.Exams, ExamRecord{When: time.Now(), Score: score, Passed: passed, Total: len(e.IDs), Minutes: int(took.Minutes()), Failed: failed})
	p.save()
	(&Session{Dirty: []string{"node1", "node2"}}).save()
	os.Remove(examFile())
	fmt.Println()
	verdict := red("FAIL")
	if score >= 210 {
		verdict = green("PASS")
	}
	fmt.Printf("%s  %d/300 (%d of %d tasks) in %s, limit %d min.\n", verdict, score, passed, len(e.IDs), fmtDuration(took), e.Minutes)
	if over := took - time.Duration(e.Minutes)*time.Minute; over > 0 {
		fmt.Println(yellow(fmt.Sprintf("You went %s over the time limit. On the exam the clock just stops.", fmtDuration(over))))
	}
	if len(failed) > 0 {
		fmt.Printf("The %d failed tasks are scheduled for review: run `rhcsa-lab`.\n", len(failed))
	}
	fmt.Println(dim("A task counts only when every check passes, which is stricter than the real exam's partial credit."))
}
