package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Session is the task (or mock exam) in progress. It is saved to disk so you
// can quit and come back.
type Session struct {
	TaskID   string            `json:"task_id,omitempty"`
	Reason   string            `json:"reason,omitempty"`
	Nonce    string            `json:"nonce,omitempty"`
	Vars     map[string]string `json:"vars,omitempty"` // this attempt's values
	Started  time.Time         `json:"started,omitempty"`
	Hints    int               `json:"hints,omitempty"`
	Solution bool              `json:"solution,omitempty"`
	Asked    int               `json:"asked,omitempty"`
	Coached  bool              `json:"coached,omitempty"` // looked at `why`
	Recorded bool              `json:"recorded,omitempty"`
	Passed   bool              `json:"passed,omitempty"`
	Last     []CheckResult     `json:"last,omitempty"`
	Dirty    []string          `json:"dirty,omitempty"` // nodes the last task changed
	Exam     *ExamState        `json:"exam,omitempty"`
	Touched  time.Time         `json:"touched,omitempty"` // last saved
}

func loadSession() *Session {
	s := &Session{}
	if err := readJSON(sessionPath(), s); err != nil && !errors.Is(err, os.ErrNotExist) {
		die("the task in progress cannot be read: %v\nRemove %s to go on without it.", err, sessionPath())
	}
	return s
}

// errChanged: the lab is open twice, and the other one moved on.
var errChanged = errors.New("the task was ended or replaced in another terminal")

// same reports whether both are the same attempt.
func (s *Session) same(o *Session) bool {
	if (s.Exam == nil) != (o.Exam == nil) || s.Exam != nil && !s.Exam.Started.Equal(o.Exam.Started) {
		return false
	}
	return s.TaskID == o.TaskID && s.Nonce == o.Nonce
}

// refresh takes over what another terminal did to this attempt (a hint, a
// submit). It returns false when the attempt is over.
func (s *Session) refresh() bool {
	cur := loadSession()
	if !s.same(cur) {
		return false
	}
	*s = *cur
	return true
}

// save updates the attempt in progress. When another terminal has replaced
// it, there is nothing left to update.
func (s *Session) save() {
	if s.same(loadSession()) {
		s.replace()
	}
}

// replace makes s the session, whatever was there.
func (s *Session) replace() {
	s.Touched = time.Now()
	if err := writeJSON(sessionPath(), s); err != nil {
		die("saving session: %v", err)
	}
}

// errStale: the task in progress was changed by an update of the lab, or its
// setup never finished.
var errStale = errors.New("the task in progress cannot be continued: an update changed it, or its setup was interrupted")

// task returns the task in progress with this attempt's values filled in,
// nil when there is none.
func (s *Session) task() (*Task, error) {
	if s.TaskID == "" {
		return nil, nil
	}
	t := taskByID(s.TaskID)
	if t == nil || t.ID != s.TaskID || !t.current(s.Vars) || s.Started.IsZero() {
		return nil, errStale
	}
	return t.with(s.Vars, s.Nonce)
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
func runSetup(t *Task) error {
	var names []string
	for n := range t.Setup {
		names = append(names, n)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, name := range names {
		out, code, err := runOn(mustNode(name), "set -e\n"+t.Setup[name], 10*time.Minute)
		if err != nil {
			return fmt.Errorf("preparing %s: %v", name, err)
		}
		if code != 0 {
			return fmt.Errorf("preparing %s failed (exit status %d):\n%s", name, code, lastLines(out, 15))
		}
		// The learner may press the reset button next. The boot loader reads
		// /boot without its journal, so it has to be complete on the disk.
		runOn(mustNode(name), "sync; fsfreeze -f /boot && fsfreeze -u /boot", time.Minute)
	}
	return nil
}

// prepare puts fresh nodes into the starting state of the tasks, in their
// order. A failure can be bad luck (a slow network, a busy computer), so it
// gets a second try.
func prepare(tasks []*Task) error {
	try := func() error {
		// Both nodes, whatever the tasks use: nothing of the last one stays.
		if err := prepareNodes([]string{"node1", "node2"}, nil); err != nil {
			return err
		}
		for _, t := range tasks {
			if err := runSetup(t); err != nil {
				return fmt.Errorf("task %s: %v", t.ID, err)
			}
		}
		return nil
	}
	err := try()
	if err != nil {
		info("%v", err)
		info("once more, from clean nodes")
		err = try()
	}
	return err
}

// startTask prepares the nodes for a task and returns it with its values
// filled in. vars is nil for new values.
func startTask(raw *Task, reason string, vars map[string]string) (*Task, *Session, error) {
	defer lockLab()()
	old := loadSession()
	if old.Exam != nil {
		return nil, nil, fmt.Errorf("a mock exam is in progress (`rhcsa-lab exam` shows it, `rhcsa-lab exam abort` drops it)")
	}
	if vars == nil {
		p := loadProgress()
		var err error
		if vars, _, err = raw.drawFresh(p.Seen[raw.ID], nil); err != nil {
			return nil, nil, err
		}
		p.Seen[raw.ID] = vars
		p.save()
	}
	s := &Session{TaskID: raw.ID, Reason: reason, Nonce: randomToken(5), Vars: vars}
	t, err := raw.with(vars, s.Nonce)
	if err != nil {
		return nil, nil, err
	}
	// From here on the last task is gone and this one is not ready yet. If
	// the setup is interrupted, nobody should work on what it left.
	s.Dirty = []string{"node1", "node2"}
	(&Session{Dirty: s.Dirty}).replace()
	if err := prepare([]*Task{t}); err != nil {
		return nil, nil, err
	}
	s.Started = time.Now()
	s.replace()
	return t, s, nil
}

// bringUp starts the nodes with what is on their disks. One that does not
// boot is the learner's to repair on the console.
func bringUp() {
	defer lockLab()()
	err := prepareNodes(nil, nil)
	if err == nil {
		return
	}
	for _, n := range allNodes {
		if !isRunning(n) {
			die("%v", err)
		}
	}
	fmt.Println(yellow(err.Error() + ". Its console shows why (`console`)."))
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
	fmt.Println(strings.TrimRight(t.Text, "\n"))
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
	fmt.Println(dim("  why             what the failed checks are about and where to look"))
	fmt.Println(dim("  hint            next hint        solution   show the commands and why"))
	fmt.Println(dim("  ask <question>  ask the tutor about this task"))
	fmt.Println(dim("  video           the review video that walks through this topic"))
	fmt.Println(dim("  restart         clean nodes, same values     again   same task with new values"))
	fmt.Println(dim("  task  time  skip  next  quit"))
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
		if len(failures(rs)) > 0 {
			fmt.Println(dim("`why` explains the failed checks and where to look. Like `hint`, it counts as help."))
		}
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
	case "why":
		showWhy(t, s)
	case "ask":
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
	var before []CheckResult
	for _, name := range t.CheckNodes() {
		if n := mustNode(name); !isRunning(n) {
			info("%s is powered off: starting it...", name)
			ensureUp(n) // if it does not boot, that shows below
		}
	}
	if final && t.NeedsReboot() {
		before = runChecks(t, false, nil)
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
		// A busy computer can be slow to answer. Only a node that stays away
		// counts as down.
		patience := 20 * time.Second
		if final {
			patience = 2 * time.Minute
		}
		if down[name] == "" {
			if err := waitUp(mustNode(name), patience); err != nil {
				down[name] = err.Error() + ". Look at it with `console " + name + "`."
			}
		}
	}
	rs := runChecks(t, final || !t.NeedsReboot(), down)
	if len(down) == 0 {
		markLost(before, rs)
	}
	s.Last = rs
	s.save()
	return rs
}

// submit grades for real and, the first time, records the result.
func submit(t *Task, s *Session) bool {
	defer lockLab()()
	if !s.refresh() {
		fmt.Println(yellow("Not graded: " + errChanged.Error() + "."))
		return false
	}
	took := time.Since(s.Started)
	rs := grade(t, s, true)
	pass := allPass(rs)
	multi := len(t.CheckNodes()) > 1
	fmt.Println()
	if pass || s.Recorded {
		printResults(rs, multi)
	} else {
		// The attempt is about to be recorded: nothing is given away any more.
		printReport(rs, multi)
	}
	if anyDown(rs) {
		fmt.Println(dim("Repair it on the console and `submit` again, or `restart` with clean nodes."))
	}
	fmt.Println()
	if s.Recorded {
		if pass {
			s.Passed = true
			s.save()
			fmt.Println(green("Passed.") + " The first attempt is what was scheduled, so this one still comes back soon.")
		} else {
			fmt.Println(red("Not yet.") + dim(" `why` explains the failed checks."))
		}
		return pass
	}
	g := gradeAgain
	note := ""
	switch {
	case !pass:
		note = "It comes back in 10 minutes, with other values. Keep going (`submit` again), or `hint`, `solution`, `ask`."
	case s.Solution:
		note = "You looked at the solution, so it comes back in 10 minutes to do from memory."
	case s.Hints > 0 || s.Asked > 0 || s.Coached:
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

// showWhy explains the failed checks of the last grading, or grades first.
func showWhy(t *Task, s *Session) {
	if len(failures(s.Last)) == 0 || !s.Recorded {
		grade(t, s, false)
	}
	fmt.Println()
	if len(failures(s.Last)) == 0 {
		if t.NeedsReboot() && !s.Recorded {
			fmt.Println("No check fails right now. `submit` reboots first, so ask yourself what of this is still there after that.")
		} else {
			fmt.Println("No check fails right now. `submit` grades for real.")
		}
		return
	}
	if !s.Recorded && !s.Coached {
		s.Coached = true
		s.save()
	}
	printWhy(s.Last)
}

func showHint(t *Task, s *Session) {
	if len(t.Hints) == 0 {
		fmt.Println("No hints for this task. Try `ask`, or `solution`.")
		return
	}
	if s.Hints >= len(t.Hints) {
		fmt.Println(dim("That was the last hint. All of them:"))
		for i, h := range t.Hints {
			fmt.Printf("  %d. %s\n", i+1, strings.TrimSpace(h))
		}
		return
	}
	h := t.Hints[s.Hints]
	s.Hints++
	s.save()
	fmt.Printf("%s %s\n", yellow(fmt.Sprintf("Hint %d/%d:", s.Hints, len(t.Hints))), strings.TrimSpace(h))
}

func showSolution(t *Task, s *Session) {
	s.Solution = true
	s.save()
	printSolution(t)
}

func printSolution(t *Task) {
	fmt.Println()
	if len(t.Solve) > 0 {
		var names []string
		for n := range t.Solve {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Println(bold("On " + n + ":"))
			fmt.Println(indent(strings.TrimSpace(t.Solve[n]), "  "))
			fmt.Println()
		}
	}
	if e := strings.TrimSpace(t.Explain); e != "" {
		fmt.Println(e)
		fmt.Println()
	}
	if printVideos(t) {
		fmt.Println()
	}
}

func cmdStart(args []string) {
	requireBuilt()
	seed, args := seedFlag(args)
	if len(args) != 1 {
		die("usage: rhcsa-lab start <task-id> [--seed N]   (`rhcsa-lab list` shows the ids)")
	}
	raw := taskByID(args[0])
	if raw == nil {
		die("no task matches %q (`rhcsa-lab list`)", args[0])
	}
	var vars map[string]string
	if seed != nil {
		var err error
		if vars, err = raw.Vars.draw(newRand(*seed), taken{}); err != nil {
			die("%v", err)
		}
	}
	t, s, err := startTask(raw, "chosen", vars)
	if err != nil {
		die("%v", err)
	}
	printTask(t, s)
	fmt.Println(dim("Run `rhcsa-lab` to work on it in the lab shell. Or use `rhcsa-lab ssh`, then `rhcsa-lab submit`."))
}

// seedFlag takes "--seed N" out of the arguments: a seed always gives the
// same values.
func seedFlag(args []string) (*uint64, []string) {
	var rest []string
	var seed *uint64
	for i := 0; i < len(args); i++ {
		if args[i] == "--seed" && i+1 < len(args) {
			n, err := strconv.ParseUint(args[i+1], 10, 64)
			if err != nil {
				die("--seed needs a number")
			}
			seed = &n
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return seed, rest
}

// current returns the task in progress for the one-shot subcommands.
func current() (*Task, *Session) {
	s := loadSession()
	if s.Exam != nil {
		die("a mock exam is in progress: use `rhcsa-lab exam` and `rhcsa-lab exam submit`")
	}
	t, err := s.task()
	if err != nil {
		die("%v. Run `rhcsa-lab` to start it again.", err)
	}
	if t == nil {
		die("no task in progress. Run `rhcsa-lab` to get one.")
	}
	return t, s
}

func endTask(s *Session) {
	if s.same(loadSession()) {
		(&Session{Dirty: s.Dirty}).replace()
	}
}

// cmdPractice is the interactive loop: pick what is due, work, grade, repeat.
// domains limits it to some of the objectives; empty means all.
func cmdPractice(domains []string) {
	requireBuilt()
	if loadSession().Exam != nil {
		die("a mock exam is in progress: `rhcsa-lab exam` shows it, `rhcsa-lab exam submit` grades it, `rhcsa-lab exam abort` drops it")
	}
	skip := map[string]bool{}
	for _, d := range domains {
		if domainNames[d] == "" {
			die("no domain %q. They are: %s", d, strings.Join(domainOrder, ", "))
		}
	}
	for _, t := range allTasks {
		if len(domains) > 0 && !contains(domains, t.Domain) {
			skip[t.ID] = true
		}
	}
	for {
		s := loadSession()
		t, err := s.task()
		var raw *Task
		var reason string
		switch {
		case err != nil:
			fmt.Println(yellow("The task you left was changed by an update of the lab, or its setup was interrupted. Starting it again."))
			if raw = taskByID(s.TaskID); raw != nil && raw.ID != s.TaskID {
				raw = nil
			}
			reason = s.Reason
			endTask(s)
		case t != nil && s.Passed:
			endTask(s) // passed from another terminal
			t = nil
		case t != nil:
			bringUp()
			// The time away does not count.
			if !s.Touched.IsZero() {
				s.Started = s.Started.Add(time.Since(s.Touched))
				s.save()
			}
			fmt.Println(dim("Resuming the task you left."))
		}
		if t == nil {
			p := loadProgress()
			if raw == nil {
				raw, reason = p.next(skip)
			}
			if raw == nil {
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
				raw, reason = ahead, "ahead"
			}
			newN, _, _, _, due := p.counts()
			fmt.Printf(dim("%d due, %d not tried yet.")+"\n", due, newN)
			if t, s, err = startTask(raw, reason, nil); err != nil {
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
		fmt.Println(dim("Commands: ssh · console · check · why · submit · hint · solution · ask · skip · quit   (`help` explains)"))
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
		if fields[0] == "lab" { // as it is typed in the shell
			if fields = fields[1:]; len(fields) == 0 {
				fields = []string{"help"}
			}
			line = strings.Join(fields, " ")
		}
		cmd, rest := strings.ToLower(fields[0]), fields[1:]
		if !s.refresh() {
			fmt.Println(yellow("The task here was ended or replaced in another terminal."))
			return true
		}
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
				ans, ok := prompt(dim("Enter for the next task, s to compare with the solution, q to stop: "))
				if ok && strings.HasPrefix(strings.ToLower(ans), "s") {
					printSolution(t)
					ans, ok = prompt(dim("Enter for the next task, q to stop: "))
				}
				endTask(s)
				if !ok || strings.HasPrefix(strings.ToLower(ans), "q") {
					leaving()
					return false
				}
				return true
			}
		case "restart", "again":
			vars, spent := s.Vars, time.Since(s.Started)
			if cmd == "again" {
				vars = nil
			}
			nt, ns, err := startTask(taskByID(t.ID), s.Reason, vars)
			if err != nil {
				fmt.Println(red(err.Error()))
				fmt.Println("Run `rhcsa-lab` to try again.")
				return false
			}
			ns.Started = ns.Started.Add(-spent) // still the same attempt
			ns.Recorded, ns.Hints, ns.Solution, ns.Asked = s.Recorded, s.Hints, s.Solution, s.Asked
			ns.Coached = s.Coached
			ns.save()
			*s, *t = *ns, *nt
			if cmd == "again" {
				printTask(t, s)
			} else {
				fmt.Println("Clean nodes, same task.")
			}
		case "skip":
			if !s.Recorded { // otherwise it has a date to come back
				skip[t.ID] = true
			}
			endTask(s)
			return true
		case "next", "n":
			if !s.Recorded {
				fmt.Println("Not graded yet: `submit` first, or `skip` to leave it for later.")
				continue
			}
			endTask(s)
			return true
		case "quit", "q", "exit":
			s.save() // the clock stops here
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
