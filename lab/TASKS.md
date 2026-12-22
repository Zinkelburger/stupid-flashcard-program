# Writing tasks

Tasks are YAML in `lab/tasks/`, one file per exam domain. `users-create` (02) and `sec-selinux-web` (10) use everything described here.

```yaml
- id: st-example            # never change an id: the learner's schedule hangs on it
  domain: storage
  title: Fixed text         # no values in the title: it is shown in the list
  minutes: 7                # a prepared candidate's time, with checking
  reboot: false             # only when nothing about the task can be lost in a reboot (default: true)
  exam: false               # not in mock exams (default: may appear)
  exam_when: who=one        # only these values may appear in a mock exam
  extra: true               # beyond the published objectives
  uses: [httpd]             # two tasks of one exam never share an entry
  late: true                # in an exam, prepared after everything else (it takes repositories away)
  console: true             # starts at the console, not in ssh
  manual: true              # the selftest cannot do it over ssh
  watch: [lvm]              # review videos, keys in task.go
  vars: {...}
  text: |                   # what the learner reads
  setup: {node1: |, node2: |}      # starting state, run as root with set -e; node2 first
  checks:
    - name: what is right when this passes
      node: node1           # default; "@where@" when a value decides, also as a key of setup, solve and do
      run: |                # exit 0 = right; `fail "what was found"` otherwise
      why: |                # coaching
      when: mode=uuid       # only for these values
      after_reboot: true    # only means something once the node has rebooted
  hints: [...]
  solve: {node1: |}         # the reference solution, set -e
  explain: |
  also: [{name:, when:, do: {node1: |}}]
  mistakes: [{name:, when:, do: {node1: |}, fails: [part of a check name], down: true if the node does not boot after it}]
```

## Values that change

A task that is the same every time teaches the answer, not the skill. Everything a learner could memorise comes from `vars`:

```yaml
vars:
  user: {pool: user}              # pools in vars.go: user group vg lv dir word password
  uid:  {int: [2000, 2900], unique: id}      # third element: the step
  how:  [uuid, label]             # one of a list
  svc:  {rows: [{name: http, port: 80}, {name: https, port: 443}]}   # sets @name@ and @port@
  mib:  {calc: "@extents@ * @pe@"}           # integers
  path: {text: "/srv/@dir@"}
```

- `@name@` is replaced in every text and script. `@NONCE@` is a random token: put it in files whose content is checked.
- `{{if eq .how "uuid"}}...{{else}}...{{end}}` makes parts depend on a value. Text, checks, hints and solution must all follow.
- Vary **what is asked** (mount by UUID or by label, size in MiB or in extents, primary or supplementary group, permanent rule by service or by port) and, for repair tasks, **what is broken**. Different numbers alone only stop copying.
- Things picked from a pool or marked `unique` never repeat within a mock exam. Mark ports, UIDs and GIDs (`unique: port`, `unique: id`).
- YAML: a value that starts with `@` or contains `: ` needs quotes.

## Checks

- Grade the result, never the method. If `man` offers three ways, all three pass. Accept what a competent examiner would accept: `/sbin/nologin` or `/usr/sbin/nologin`, UUID= or /dev/disk/by-uuid, extra options that do no harm.
- Test behaviour where you can (log in, fetch the page, run the script), configuration files only for what behaviour cannot show.
- Only grade what the text asks for. Anything graded but not stated is a bug.
- `fail` says what was found, not the command that fixes it.
- Helpers: `fail`, `pw_ok USER PW`, `mib DEVICE`, `repo_opt REPOID OPTION`.
- Never touch eth0, port 61022, /etc/lab-agent or lab-agent.service. Every exam has the root password reset, which ends with a relabel of the whole file system: a fault that is only a wrong label is gone by then, so keep it out of exams (`exam_when`). Tasks must also survive being in one exam with every other task: do not wipe shared state (/etc/fstab, vdb with other partitions, the firewall) in setup, and list real conflicts under `uses`.

## Coaching

`why` is what the learner reads after failing that check, before they have seen the solution. Name the concept, say which command shows the difference between what they have and what was asked, and name the man page. Do not give the command that fixes it. Three to five lines.

Hints go from the general idea to almost the answer.

## Proof

`rhcsa-lab selftest [-j N] [--seeds N] [task|domain ...]` runs every task on fresh nodes in scratch labs of its own:

- the checks fail at the start and pass after `solve` and a reboot, for `--seeds` sets of values;
- each `also` passes: the checks accept other correct ways. Write the way someone else would do it, not the solution with different spacing;
- each of `mistakes` is caught by the checks named in `fails`. Write the mistakes people really make: forgotten `--permanent`, `usermod -G` without `-a`, `chcon` without a rule, started but not enabled, right idea on the wrong file.

`go test ./lab` checks rendering, script syntax and the exam draw without VMs.

To work on one task by hand: `rhcsa-lab start <task> --seed N`, then `rhcsa-lab ssh`, or `rhcsa-lab exec node1 '<script>'`, then `rhcsa-lab check`, `why`, `submit`.
