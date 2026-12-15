# rhcsa-lab

Hands-on RHCSA (EX200, RHEL 10) practice. It gives you a task, you do it on a real machine, and it grades the machine the way the exam does: after a reboot. Tasks come back on a spaced-repetition schedule until you can do them cold.

The flashcards are for recall. This is for doing.

## What you get

- **Two VMs**, node1 and node2, running AlmaLinux 10 (a free rebuild of RHEL 10) under QEMU/KVM. No Red Hat account, no libvirt, no root needed on your own machine.
- **53 tasks** across the ten exam domains. Each has a starting state, checks, hints, a tested solution and an explanation.
- **Grading after a reboot.** A service you started but did not enable, a firewall rule without `--permanent`, an fstab typo: all fail here as they would on the exam.
- **Spaced repetition.** Pass unaided and in time: the task comes back in 2 days, then 5, then further out. Pass with hints: sooner. Fail or peek at the solution: 10 minutes.
- **Help when stuck.** `hint` gives the next hint, `solution` the commands and why, `ask` a tutor that sees the task and your VM's current check results, `video` the review video for the topic.
- **Mock exams.** About 20 tasks on fresh nodes, a clock, no hints, scored out of 300 with the pass mark at 210.

## Requirements

Linux with KVM (`/dev/kvm`), `qemu-kvm`, `qemu-img`, `genisoimage` (or `xorriso`), `ssh`, Go to build. About 4 GB of RAM while it runs and 3 GB of disk. The VMs need internet access for `dnf`.

On Fedora: `sudo dnf install qemu-kvm qemu-img genisoimage golang`

## Start

```
go build -o rhcsa-lab ./lab
./rhcsa-lab setup      # one time, about 10 minutes
./rhcsa-lab            # practise
```

A task opens a root shell on its node. It is a real login, so everything works as on any server: arrow keys, tab completion, history, `vim`, `man`. The lab's commands are in that shell too:

```
━━ Local storage · st-lvm-create · about 10 min · new ━━
Create a volume group and a logical volume

On node1, using the blank disk /dev/vdc: ...

── root shell on node1 · check · submit · hint · solution · ask · task · `lab` lists the rest · `exit` for the lab prompt ──
[root@node1 ~]# lsblk
[root@node1 ~]# vgcreate vgdata /dev/vdc
[root@node1 ~]# check            # grade now, no reboot, nothing recorded
[root@node1 ~]# hint
[root@node1 ~]# ask why does my LV show 800M but df shows less
[root@node1 ~]# submit           # reboot, grade, schedule the next review
```

`lab` lists the less common ones (`lab time`, `lab restart`, `lab skip`, `lab console`, `lab ssh node2`, `lab quit`).

`exit` leaves the shell for the lab prompt (`st-lvm-create>`), which takes the same commands plus `ssh`, `console` and `reboot`. That is where you land when the node cannot be logged in to: a task that starts at the console, a reboot, a broken sshd. Anything else typed there runs on the node as a single command.

You can also keep a second terminal open with `./rhcsa-lab ssh node1`; the lab's commands are then `./rhcsa-lab check`, `./rhcsa-lab submit` and so on, run on your own machine.

## On another machine

The VMs are not in the repo. Each machine downloads the AlmaLinux image and builds its own node1 and node2. It has to be an x86_64 Linux machine with KVM.

```
sudo dnf install qemu-kvm qemu-img genisoimage golang git
git clone https://github.com/Zinkelburger/stupid-flashcard-program.git
cd stupid-flashcard-program
go build -o rhcsa-lab ./lab
./rhcsa-lab setup
./rhcsa-lab
```

`setup` says so if a tool is missing or `/dev/kvm` cannot be opened.

Your review schedule stays on the machine where you practised. To carry it over, copy `~/.local/share/rhcsa-lab/progress.json` to the same path on the other machine. Nothing else in that directory needs copying.

## Commands

| | |
|---|---|
| `rhcsa-lab` | practise: the review that is due, or the next new task |
| `rhcsa-lab list` | every task, its state and when it is due |
| `rhcsa-lab stats` | progress by domain, mock exam history, what to do next |
| `rhcsa-lab start <task>` | practise one particular task |
| `rhcsa-lab exam start` / `exam` / `exam submit` | mock exam |
| `rhcsa-lab ssh [node]` | root shell |
| `rhcsa-lab console [node]` | the VM console: boot menu, emergency mode. Ctrl-] detaches |
| `rhcsa-lab reboot [node]` | press the VM's reset button and open the console |
| `rhcsa-lab status` / `up` / `down` | the VMs |
| `rhcsa-lab reset [node]` | throw away a node's changes |
| `rhcsa-lab destroy` | delete VMs and images; progress is kept |

## The machines

| | node1 | node2 |
|---|---|---|
| Role | where you work | server: NFS, NTP, web, package repository |
| Lab network (eth1) | 172.25.250.10 | 172.25.250.11 |
| Second network (eth2) | not configured (network tasks) | 10.10.10.11, fd00:10::11 |
| Blank disks | /dev/vdb, /dev/vdc, /dev/vdd (5 GiB each) | the same |

Root password on both: `redhat`. eth0 is the management interface the lab uses to reach the VMs: leave it alone, as you would on the exam.

Every task starts from clean nodes, so nothing you break carries over.

## When you are ready

`rhcsa-lab stats` says it: every task solid (review interval of a week or more) and two mock exams passed with time to spare.

Things the lab cannot give you, so practise them on purpose: finding syntax in man pages without the internet (`man -k`, the EXAMPLES sections), and reading each task literally (exact names, sizes, paths).

## Differences from the exam

- AlmaLinux 10 instead of RHEL 10. Commands and behaviour are the same; the repository URLs and GPG key name differ.
- Interfaces are named eth0..eth2 and disks vdb..vdd. On the exam, look them up with `ip link` and `lsblk`.
- The console is a serial console in your terminal, not a graphical window. The keys are the same (e, Ctrl-x in the boot menu).
- A task passes only when every check passes. The exam gives partial credit.
- The tasks are written from the published objectives, not from any real exam.

## Writing tasks

Tasks are YAML in `lab/tasks/`. Each needs `setup` (starting state), `checks` (shell snippets that exit 0 when right), and `solve` (commands that do the task). `rhcsa-lab selftest [task|domain ...]` proves a task: on fresh nodes the checks must fail, and after `solve` and a reboot they must all pass.

Data lives in `~/.local/share/rhcsa-lab` (`progress.json` is your schedule). `RHCSA_LAB_ASK` sets the tutor command (it gets the prompt on stdin); by default the lab uses `claude` if installed, then Ollama.
