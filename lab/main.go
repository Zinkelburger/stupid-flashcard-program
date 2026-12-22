// rhcsa-lab: hands-on RHCSA practice on two local VMs, with grading and
// spaced repetition.
package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const usage = `rhcsa-lab: do the RHCSA objectives on real VMs, graded after a reboot.

  rhcsa-lab setup            build the two VMs (one time, a few minutes)
  rhcsa-lab                  practise: the task that is due, or the next new one
  rhcsa-lab list             every task and when it is due
  rhcsa-lab stats            progress by domain, mock exam history
  rhcsa-lab practise <domain>...   only these objectives (storage, security, ...)
  rhcsa-lab start <task>     practise one particular task
  rhcsa-lab exam [start|task <n>|submit|abort]   timed mock exam, about 20 tasks
  rhcsa-lab exam review [n]  go over the last mock exam, with solutions

Names, sizes, ports and faults change every time a task comes back.

Practising puts you in a root shell on the task's node, where check, why, submit,
hint, solution, ask and task are commands (` + "`lab`" + ` lists the rest). From another
terminal, while a task is open:
  rhcsa-lab ssh [node1|node2]       root shell on a node
  rhcsa-lab console [node1|node2]   the VM console (boot menu, emergency mode)
  rhcsa-lab reboot [node1|node2]    press the VM's reset button and open its console
  rhcsa-lab check                   grade without rebooting or recording
  rhcsa-lab submit                  reboot if the task needs it, grade, schedule the next review
  rhcsa-lab why                     what the failed checks are about
  rhcsa-lab hint | solution | ask <question> | task

The machines:
  rhcsa-lab status | up | down      see, start or stop the VMs
  rhcsa-lab reset [node]            throw away a node's changes
  rhcsa-lab destroy                 delete the VMs and images (progress is kept)
`

func main() {
	args := os.Args[1:]
	cmd := "practice"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	nodeArg := func(def string) Node {
		if len(args) > 0 {
			name := args[0]
			if name == "1" || name == "2" {
				name = "node" + name
			}
			args = args[1:]
			return mustNode(name)
		}
		return mustNode(def)
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
	case "setup":
		cmdSetup(args)
	case "practice", "practise":
		cmdPractice(args)
	case "list", "ls":
		cmdList()
	case "stats":
		cmdStats()
	case "start":
		cmdStart(args)
	case "exam":
		cmdExam(args)
	case "selftest":
		cmdSelftest(args)
	case "selftest-case":
		cmdSelftestCase(args)
	case "status":
		cmdStatus()
	case "up":
		requireBuilt()
		bringUp()
		cmdStatus()
	case "down":
		var wg sync.WaitGroup
		for _, n := range allNodes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if isRunning(n) {
					syncDisks(n)
				}
				stopNode(n)
			}()
		}
		wg.Wait()
		fmt.Println("VMs stopped. Their disks are kept; `rhcsa-lab up` or `rhcsa-lab` starts them again.")
	case "reset":
		requireBuilt()
		names := []string{"node1", "node2"}
		if len(args) > 0 {
			names = []string{nodeArg("node1").Name}
		}
		defer lockLab()()
		if err := forNodes(names, resetNode); err != nil {
			die("%v", err)
		}
		fmt.Printf("%s back to a clean state.\n", strings.Join(names, " and "))
	case "destroy":
		ans, _ := prompt("Delete the VMs, base images and the downloaded image? Progress is kept. [y/N] ")
		if !strings.HasPrefix(strings.ToLower(ans), "y") {
			return
		}
		for _, n := range allNodes {
			stopNode(n)
		}
		for _, d := range []string{runDir(), warmDir(), baseDir(), imagesDir()} {
			os.RemoveAll(d)
		}
		os.Remove(sessionPath())
		fmt.Println("Removed. `rhcsa-lab setup` builds the lab again.")
	case "ssh":
		def := "node1"
		if s := loadSession(); s.TaskID != "" {
			if t := taskByID(s.TaskID); t != nil {
				def = t.Nodes[0]
			}
		}
		n := nodeArg(def)
		if err := sshInteractive(n, args); err != nil {
			die("%v", err)
		}
	case "console":
		if err := console(nodeArg("node1")); err != nil {
			die("%v", err)
		}
	case "reboot":
		// The reset button, then straight to the console so the boot menu
		// is not missed.
		n := nodeArg("node1")
		if err := hardReset(n); err != nil {
			die("%v", err)
		}
		if err := console(n); err != nil {
			die("%v", err)
		}
	case "task":
		t, s := current()
		printTask(t, s)
	case "check":
		t, s := current()
		rs := grade(t, s, false)
		printResults(rs, len(t.CheckNodes()) > 1)
	case "submit":
		t, s := current()
		if submit(t, s) {
			fmt.Println(dim("`rhcsa-lab solution` shows the reference solution to compare with; `rhcsa-lab` goes on to the next task."))
		}
	case "why":
		t, s := current()
		showWhy(t, s)
	case "hint":
		t, s := current()
		showHint(t, s)
	case "solution":
		t, s := current()
		showSolution(t, s)
	case "ask":
		t, s := current()
		askTutor(t, s, strings.Join(args, " "))
	case "boot":
		// rhcsa-lab boot <node>: fresh disks and start, without waiting for
		// the grader. For debugging a base image.
		n := nodeArg("node1")
		stopNode(n)
		if err := freshDisks(n); err != nil {
			die("%v", err)
		}
		if err := startNode(n, diskPath(n), ""); err != nil {
			die("%v", err)
		}
	case "exec":
		// rhcsa-lab exec <node> <script>: run a script through the grader
		// channel. For debugging tasks. The script arrives on stdin, which
		// programs like ausearch would read from, so they get none.
		n := nodeArg("node1")
		out, code, err := runOn(n, "{\n"+strings.Join(args, " ")+"\n} </dev/null", 10*time.Minute)
		fmt.Print(out)
		if err != nil {
			die("%v", err)
		}
		os.Exit(code)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}
