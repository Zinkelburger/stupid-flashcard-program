package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Session is the task (or mock exam) in progress. It is saved to disk so you
// can quit and come back.
type Session struct {
	TaskID   string        `json:"task_id,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Nonce    string        `json:"nonce,omitempty"`
	Started  time.Time     `json:"started,omitempty"`
	Hints    int           `json:"hints,omitempty"`
	Solution bool          `json:"solution,omitempty"`
	Asked    int           `json:"asked,omitempty"`
	Recorded bool          `json:"recorded,omitempty"`
	Passed   bool          `json:"passed,omitempty"`
	Last     []CheckResult `json:"last,omitempty"`
	Dirty    []string      `json:"dirty,omitempty"` // nodes the last task changed
	Exam     *ExamState    `json:"exam,omitempty"`
}

func loadSession() *Session {
	s := &Session{}
	readJSON(sessionPath(), s)
	return s
}

func (s *Session) save() {
	if err := writeJSON(sessionPath(), s); err != nil {
		die("saving session: %v", err)
	}
}

func requireBuilt() {
	for _, n := range allNodes {
		if !fileExists(baseOK(n)) {
			die("the lab is not built yet. Run `rhcsa-lab setup` first (one time, a few minutes).")
		}
	}
}

// prepareNodes resets the listed nodes plus any left dirty, and makes sure
// the rest are running.
func prepareNodes(reset []string, dirty []string) error {
	for _, d := range dirty {
		if !contains(reset, d) {
			reset = append(reset, d)
		}
	}
	var keep []string
	for _, n := range allNodes {
		if !contains(reset, n.Name) {
			keep = append(keep, n.Name)
		}
	}
	sort.Strings(reset)
	if len(reset) > 0 {
		info("fresh %s...", strings.Join(reset, " and "))
	}
	errc := make(chan error, 2)
	go func() { errc <- forNodes(reset, resetNode) }()
	go func() { errc <- forNodes(keep, ensureUp) }()
	for i := 0; i < 2; i++ {
		if err := <-errc; err != nil {
			return err
		}
	}
	return nil
}

// runSetup puts the nodes into the task's starting state. node2 goes first:
// it is the server that node1's setup may rely on.
func runSetup(t *Task, nonce string) error {
	var names []string
	for n := range t.Setup {
		names = append(names, n)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		out, code, err := runOn(mustNode(name), "set -e\n"+fill(t.Setup[name], nonce), 10*time.Minute)
		if err != nil {
			return fmt.Errorf("preparing %s: %v", name, err)
		}
		if code != 0 {
			return fmt.Errorf("preparing %s failed:\n%s", name, lastLines(out, 15))
		}
	}
	return nil
}

func startTask(t *Task, reason string) (*Session, error) {
	old := loadSession()
	if old.Exam != nil {
		return nil, fmt.Errorf("a mock exam is in progress (`rhcsa-lab exam` shows it, `rhcsa-lab exam abort` drops it)")
	}
	if err := prepareNodes(append([]string{}, t.Nodes...), old.Dirty); err != nil {
		return nil, err
	}
	s := &Session{TaskID: t.ID, Reason: reason, Nonce: randomToken(5), Dirty: append([]string{}, t.Nodes...)}
	s.save() // nodes are dirty from here on, even if setup fails
	if err := runSetup(t, s.Nonce); err != nil {
		return nil, err
	}
	s.Started = time.Now()
	s.save()
	return s, nil
}

func printTask(t *Task, s *Session) {
	tag := ""
	switch s.Reason {
	case "review":
		tag = "review"
	case "new":
		tag = "new"
	}
	head := fmt.Sprintf("%s · %s · about %d min", domainNames[t.Domain], t.ID, t.Minutes)
	if tag != "" {
		head += " · " + tag
	}
	fmt.Println()
	fmt.Println(cyan("━━ " + head + " ━━"))
	fmt.Println(bold(t.Title))
	fmt.Println()
	fmt.Println(strings.TrimRight(fill(t.Text, s.Nonce), "\n"))
	fmt.Println()
	if t.NeedsReboot() {
		fmt.Println(dim("Graded after a reboot, like the exam."))
	}
}

func printHelp(t *Task) {
	node := t.Nodes[0]
	fmt.Println(dim("  ssh [node]      root shell on " + node + " (or the node you name), with check, submit, hint... in it; `exit` comes back here"))
	fmt.Println(dim("  console [node]  the VM's console: boot menu, emergency mode"))
	fmt.Println(dim("  reboot [node]   press the VM's reset button and open its console"))
	fmt.Println(dim("  check           grade now, no reboot, nothing recorded"))
	fmt.Println(dim("  submit          reboot if the task needs it, grade, and schedule the next review"))
	fmt.Println(dim("  hint            next hint        solution   show the commands and why"))
	fmt.Println(dim("  ask <question>  ask the tutor about this task"))
	fmt.Println(dim("  video           the review video that walks through this topic"))
	fmt.Println(dim("  task  time  restart  skip  next  quit"))
	fmt.Println(dim("  anything else   runs on " + node + " as a single command"))
}

// quickCommand runs the commands that only look at the task or the nodes.
// They work the same at the lab prompt and inside the lab shell. confirm is
// asked before the solution is shown for the first time. It returns false
// when cmd is not one of them.
func quickCommand(t *Task, s *Session, cmd, arg string, confirm func() bool) bool {
	switch cmd {
	case "task", "t":
		printTask(t, s)
	case "time":
		fmt.Printf("%s so far, budget %d min.\n", fmtDuration(time.Since(s.Started)), t.Minutes)
	case "check":
		rs := grade(t, s, false)
		fmt.Println()
		printResults(rs, len(t.CheckNodes()) > 1)
		fmt.Println()
		if t.NeedsReboot() {
			fmt.Println(dim("Not recorded. `submit` reboots and grades for real."))
		} else {
			fmt.Println(dim("Not recorded. `submit` grades for real."))
		}
	case "hint":
		showHint(t, s)
	case "video", "videos", "watch":
		if !printVideos(t) {
			fmt.Println("No review video for this task.")
		}
	case "solution", "answer":
		if !s.Recorded && !s.Solution && !confirm() {
			return true
		}
		showSolution(t, s)
	case "ask", "why":
		if !s.Recorded {
			s.Asked++
			s.save()
		}
		askTutor(t, s, strings.TrimSpace(arg))
	default:
		return false
	}
	return true
}

// grade runs the checks. final means "as the exam would": reboot first when
// the task asks for it.
func grade(t *Task, s *Session, final bool) []CheckResult {
	down := map[string]string{}
	if final && t.NeedsReboot() {
		info("rebooting %s...", strings.Join(t.Nodes, " and "))
		type res struct {
			name string
			err  error
		}
		ch := make(chan res, len(t.Nodes))
		for _, name := range t.Nodes {
			go func() { ch <- res{name, rebootNode(mustNode(name))} }()
		}
		for range t.Nodes {
			if r := <-ch; r.err != nil {
				down[r.name] = r.err.Error() + ". On the exam every task on this node would score zero. Look at it with `console " + r.name + "`."
			}
		}
	}
	for _, name := range t.CheckNodes() {
		if down[name] == "" && !agentUp(mustNode(name)) {
			down[name] = name + " is not reachable (still booting, powered off, or stuck in emergency mode: `console " + name + "`)."
		}
	}
	rs := runChecks(t, s.Nonce, final || !t.NeedsReboot(), down)
	s.Last = rs
	s.save()
	return rs
}

// submit grades for real and, the first time, records the result.
func submit(t *Task, s *Session) bool {
	took := time.Since(s.Started)
	rs := grade(t, s, true)
	pass := allPass(rs)
	multi := len(t.CheckNodes()) > 1
	fmt.Println()
	printResults(rs, multi)
	fmt.Println()
	if s.Recorded {
		if pass {
			s.Passed = true
			s.save()
			fmt.Println(green("Passed.") + " The first attempt is what was scheduled, so this one still comes back soon.")
		} else {
			fmt.Println(red("Not yet."))
		}
		return pass
	}
	g := gradeAgain
	note := ""
	switch {
	case !pass:
		note = "It comes back in 10 minutes. Keep going (`submit` again), or `hint`, `solution`, `ask`."
	case s.Solution:
		note = "You looked at the solution, so it comes back in 10 minutes to do from memory."
	case s.Hints > 0 || s.Asked > 0:
		g = gradeHard
		note = "Passed with help."
	case took > time.Duration(t.Minutes)*2*time.Minute:
		g = gradeHard
		note = fmt.Sprintf("Passed, but it took %s against a budget of %d min.", fmtDuration(took), t.Minutes)
	default:
		g = gradeGood
		note = fmt.Sprintf("Passed in %s.", fmtDuration(took))
	}
	p := loadProgress()
	tp := p.record(t.ID, g, took)
	p.save()
	s.Recorded = true
	s.Passed = pass
	s.save()
	if pass {
		fmt.Printf("%s %s Next review %s.\n", green("✓"), note, fmtDue(tp.Due))
	} else {
		fmt.Printf("%s %s\n", red("✗ Not passed."), note)
	}
	return pass
}

func showHint(t *Task, s *Session) {
	if len(t.Hints) == 0 {
		fmt.Println("No hints for this task. Try `ask`, or `solution`.")
		return
	}
	if s.Hints >= len(t.Hints) {
		fmt.Println(dim("That was the last hint. All of them:"))
		for i, h := range t.Hints {
			fmt.Printf("  %d. %s\n", i+1, strings.TrimSpace(fill(h, s.Nonce)))
		}
		return
	}
	h := t.Hints[s.Hints]
	s.Hints++
	s.save()
	fmt.Printf("%s %s\n", yellow(fmt.Sprintf("Hint %d/%d:", s.Hints, len(t.Hints))), strings.TrimSpace(fill(h, s.Nonce)))
}

func showSolution(t *Task, s *Session) {
	s.Solution = true
	s.save()
	fmt.Println()
	if len(t.Solve) > 0 {
		var names []string
		for n := range t.Solve {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Println(bold("On " + n + ":"))
			fmt.Println(indent(strings.TrimSpace(fill(t.Solve[n], s.Nonce)), "  "))
			fmt.Println()
		}
	}
	if e := strings.TrimSpace(t.Explain); e != "" {
		fmt.Println(fill(e, s.Nonce))
		fmt.Println()
	}
	if printVideos(t) {
		fmt.Println()
	}
}

func cmdStart(args []string) {
	requireBuilt()
	if len(args) != 1 {
		die("usage: rhcsa-lab start <task-id>   (`rhcsa-lab list` shows the ids)")
	}
	t := taskByID(args[0])
	if t == nil {
		die("no task matches %q (`rhcsa-lab list`)", args[0])
	}
	s, err := startTask(t, "chosen")
	if err != nil {
		die("%v", err)
	}
	printTask(t, s)
	fmt.Println(dim("Work with `rhcsa-lab ssh`, then `rhcsa-lab submit`; or run `rhcsa-lab` for the interactive prompt."))
}

// current returns the task in progress for the one-shot subcommands.
func current() (*Task, *Session) {
	s := loadSession()
	if s.Exam != nil {
		die("a mock exam is in progress: use `rhcsa-lab exam` and `rhcsa-lab exam submit`")
	}
	if s.TaskID == "" {
		die("no task in progress. Run `rhcsa-lab` to get one.")
	}
	t := taskByID(s.TaskID)
	if t == nil {
		die("the task in progress (%s) no longer exists. Run `rhcsa-lab` for a new one.", s.TaskID)
	}
	return t, s
}

func endTask(s *Session) {
	next := &Session{Dirty: s.Dirty}
	next.save()
}

// cmdPractice is the interactive loop: pick what is due, work, grade, repeat.
func cmdPractice() {
	requireBuilt()
	if loadSession().Exam != nil {
		die("a mock exam is in progress: `rhcsa-lab exam` shows it, `rhcsa-lab exam submit` grades it, `rhcsa-lab exam abort` drops it")
	}
	skip := map[string]bool{}
	for {
		s := loadSession()
		var t *Task
		if s.TaskID != "" {
			t = taskByID(s.TaskID)
		}
		if t != nil {
			if err := prepareNodes(nil, nil); err != nil {
				die("%v", err)
			}
			fmt.Println(dim("Resuming the task you left."))
		} else {
			p := loadProgress()
			var reason string
			t, reason = p.next(skip)
			if t == nil {
				ahead := p.soonest(skip)
				if ahead == nil {
					fmt.Println("Nothing left to practise right now.")
					return
				}
				fmt.Printf("Nothing is due. The next review (%s) is due %s.\n", ahead.ID, fmtDue(p.Tasks[ahead.ID].Due))
				ans, ok := prompt("Practise it now anyway? [y/N] ")
				if !ok || !strings.HasPrefix(strings.ToLower(ans), "y") {
					fmt.Println("Come back then, or run a mock exam with `rhcsa-lab exam`.")
					return
				}
				t, reason = ahead, "ahead"
			}
			newN, _, _, _, due := p.counts()
			fmt.Printf(dim("%d due, %d not tried yet.")+"\n", due, newN)
			var err error
			s, err = startTask(t, reason)
			if err != nil {
				die("%v", err)
			}
		}
		printTask(t, s)
		if !taskLoop(t, s, skip) {
			return
		}
	}
}

// taskLoop is one task: a root shell on its node, with the lab prompt behind
// it. Commands come from either. It returns false to leave the lab.
func taskLoop(t *Task, s *Session, skip map[string]bool) bool {
	self, _ := os.Executable()
	node := mustNode(t.Nodes[0])
	// Straight into the shell, unless the task is about getting in at all.
	inShell := onTerminal() && !t.Console
	if !inShell {
		fmt.Println(dim("Commands: ssh · console · check · submit · hint · solution · ask · skip · quit   (`help` explains)"))
	}
	ranOnNode := false
	for {
		var line string
		fromShell := inShell
		if inShell {
			var err error
			line, err = labShell(node, t, s)
			if err != nil {
				fmt.Println(red(err.Error()))
			}
			if line == "" {
				inShell = false
				fmt.Println(dim("Lab prompt. `ssh` goes back to the shell on " + node.Name + ", `help` lists the rest, `quit` leaves."))
				continue
			}
		} else {
			var ok bool
			line, ok = promptCommand(bold(t.ID + "> "))
			if !ok {
				fmt.Println()
				return false
			}
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		cmd, rest := strings.ToLower(fields[0]), fields[1:]
		nodeArg := func(def Node) Node {
			if len(rest) > 0 {
				name := rest[0]
				if name == "1" || name == "2" {
					name = "node" + name
				}
				if n, ok := nodeByName(name); ok {
					return n
				}
				fmt.Printf("no node %q, using %s\n", rest[0], def.Name)
			}
			return def
		}
		// A command given in the shell goes back to the shell afterwards.
		inShell = fromShell
		switch cmd {
		case "help", "?", "h":
			printHelp(t)
		case "ssh", "s", "shell":
			node = nodeArg(node)
			inShell = true
		case "console", "c":
			// A separate process, so its terminal handling cannot leak
			// into this prompt.
			if err := interactive(self, "console", nodeArg(node).Name); err != nil {
				fmt.Println(red(err.Error()))
			}
		case "reboot":
			if err := interactive(self, "reboot", nodeArg(node).Name); err != nil {
				fmt.Println(red(err.Error()))
			}
		case "submit", "done", "grade":
			if submit(t, s) {
				ans, ok := prompt(dim("Enter for the next task, q to stop: "))
				endTask(s)
				if !ok || strings.HasPrefix(strings.ToLower(ans), "q") {
					leaving()
					return false
				}
				return true
			}
		case "restart":
			ns, err := startTask(t, s.Reason)
			if err != nil {
				fmt.Println(red(err.Error()))
				inShell = false
				continue
			}
			ns.Recorded, ns.Hints, ns.Solution, ns.Asked = s.Recorded, s.Hints, s.Solution, s.Asked
			ns.save()
			*s = *ns
			fmt.Println("Clean nodes, same task.")
		case "skip":
			skip[t.ID] = true
			endTask(s)
			return true
		case "next", "n":
			if !s.Recorded {
				fmt.Println("Not graded yet: `submit` first, or `skip` to leave it for later.")
				continue
			}
			skip[t.ID] = true
			endTask(s)
			return true
		case "quit", "q", "exit":
			leaving()
			return false
		default:
			confirm := func() bool {
				ans, _ := prompt("Seeing the solution counts this attempt as failed. Show it? [y/N] ")
				return strings.HasPrefix(strings.ToLower(ans), "y")
			}
			if quickCommand(t, s, cmd, strings.TrimSpace(line[len(fields[0]):]), confirm) {
				continue
			}
			// Not a lab command: it is meant for the node.
			if err := sshInteractive(mustNode(t.Nodes[0]), []string{line}); err != nil {
				fmt.Println(red(err.Error()))
			} else if !ranOnNode {
				ranOnNode = true
				fmt.Println(dim("That ran on " + t.Nodes[0] + " as a single command: no `cd` or variables carry over. `ssh` opens the shell."))
			}
		}
	}
}

func leaving() {
	fmt.Println(dim("The VMs keep running. `rhcsa-lab down` stops them; `rhcsa-lab` picks up where you left."))
}
