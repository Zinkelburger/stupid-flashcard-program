package main

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

const tutorSystem = `You are a tutor for someone practising for the RHCSA exam (EX200, RHEL 10) on lab VMs running AlmaLinux 10. They are in the middle of the hands-on task below and are stuck or curious.

Teach the way a good instructor would at their shoulder: name the concept they are missing, point at the command or man page that would show it (the exam has no internet, only man pages and /usr/share/doc), and give the next step. Do not hand over the full command sequence unless they ask for the solution outright. If the check results or their latest commands show what went wrong, say which command it was and what it did instead.

The lab: node1 (172.25.250.10) and node2 (172.25.250.11), root password "redhat". eth0 is the management interface and must be left alone; eth1 is the lab network between the nodes; eth2 is free for network tasks. Blank disks /dev/vdb, /dev/vdc, /dev/vdd. node2 serves NFS (/exports/...), NTP, a web server and a package repository at http://node2.lab.example.com/repo.

Answer in plain text for a terminal: short paragraphs, commands on their own lines, no markdown headings or tables. Keep it under 200 words unless asked for more.`

func tutorPrompt(t *Task, s *Session, history, question string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "TASK (%s, %s):\n%s\n\n", t.ID, domainNames[t.Domain], strings.TrimSpace(t.Text))
	b.WriteString("REFERENCE SOLUTION (the learner has ")
	if s.Solution {
		b.WriteString("already seen this):\n")
	} else {
		b.WriteString("NOT seen this; do not paste it):\n")
	}
	var names []string
	for n := range t.Solve {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "# on %s\n%s\n", n, strings.TrimSpace(t.Solve[n]))
	}
	if e := strings.TrimSpace(t.Explain); e != "" {
		fmt.Fprintf(&b, "\nNOTES:\n%s\n", e)
	}
	if len(s.Last) > 0 {
		b.WriteString("\nCURRENT CHECK RESULTS on their VM:\n")
		for _, r := range s.Last {
			switch {
			case r.Skipped:
				fmt.Fprintf(&b, "- (only checked after reboot) %s\n", r.Name)
			case r.Pass:
				fmt.Fprintf(&b, "- PASS %s: %s\n", r.Node, r.Name)
			default:
				fmt.Fprintf(&b, "- FAIL %s: %s", r.Node, r.Name)
				if r.Detail != "" {
					fmt.Fprintf(&b, " [%s]", strings.ReplaceAll(r.Detail, "\n", " / "))
				}
				b.WriteString("\n")
			}
		}
	}
	if history != "" {
		fmt.Fprintf(&b, "\nTHE LEARNER'S LATEST COMMANDS (root's shell history, oldest first):\n%s\n", history)
	}
	if question == "" {
		question = "I'm stuck. What should I look at next?"
	}
	fmt.Fprintf(&b, "\nLEARNER'S QUESTION:\n%s\n", question)
	return b.String()
}

// askTutor sends the task, the current check results and the question to a
// language model. It uses the `claude` command if present, then Ollama; set
// RHCSA_LAB_ASK to a shell command that reads the prompt on stdin to use
// something else.
func askTutor(t *Task, s *Session, question string) {
	info("checking the VM so the tutor can see where you are...")
	grade(t, s, false)
	// What they typed says more about a mistake than its result does.
	history, _, _ := runOn(mustNode(t.Nodes[0]), "tail -n 40 /root/.bash_history 2>/dev/null", 10*time.Second)
	user := tutorPrompt(t, s, strings.TrimSpace(history), question)

	var cmd *exec.Cmd
	if custom := os.Getenv("RHCSA_LAB_ASK"); custom != "" {
		cmd = exec.Command("sh", "-c", custom)
		cmd.Stdin = strings.NewReader(tutorSystem + "\n\n" + user)
	} else if path, err := exec.LookPath("claude"); err == nil {
		cmd = exec.Command(path, "-p", "--tools", "", "--no-session-persistence", "--system-prompt", tutorSystem)
		cmd.Stdin = strings.NewReader(user)
	} else if path, err := exec.LookPath("ollama"); err == nil {
		model := os.Getenv("RHCSA_LAB_OLLAMA_MODEL")
		if model == "" {
			model = "llama3.2"
		}
		cmd = exec.Command(path, "run", model)
		cmd.Stdin = strings.NewReader(tutorSystem + "\n\n" + user)
	} else {
		fmt.Println("No tutor available: install the `claude` command or Ollama, or set RHCSA_LAB_ASK.")
		fmt.Println("Meanwhile: `hint` gives the next hint, `solution` shows the commands.")
		return
	}
	cmd.Dir = labHome()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	fmt.Println()
	if err := cmd.Run(); err != nil {
		fmt.Println(red("The tutor command failed: " + err.Error()))
		fmt.Println("`hint` and `solution` still work.")
	} else if !s.Recorded {
		s.Asked++
		s.save()
	}
	fmt.Println()
}
