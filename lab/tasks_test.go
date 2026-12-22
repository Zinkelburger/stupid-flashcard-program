package main

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
)

// Every task renders with many different values, and every script in it is
// valid bash.
func TestTasksRender(t *testing.T) {
	for _, raw := range allTasks {
		t.Run(raw.ID, func(t *testing.T) {
			t.Parallel()
			seen := map[string]bool{}
			for seed := uint64(1); seed <= 60; seed++ {
				task, err := seeded(raw, seed)
				if err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
				vars, _ := raw.Vars.draw(newRand(seed), taken{})
				seen[fmtVars(vars)] = true
				if len(task.Checks) == 0 || len(task.Hints) == 0 || len(task.Solve) == 0 {
					t.Fatalf("seed %d: no checks, hints or solution left (%s)", seed, fmtVars(vars))
				}
				if seed > 6 {
					continue
				}
				var all strings.Builder
				add := func(s string) { fmt.Fprintf(&all, "(\n%s\n)\n", s) }
				for _, m := range []map[string]string{task.Setup, task.Solve} {
					for _, s := range m {
						add(s)
					}
				}
				for _, a := range append(task.Also, task.Mistakes...) {
					for _, s := range a.Do {
						add(s)
					}
				}
				for _, c := range task.Checks {
					add(c.Run)
				}
				cmd := exec.Command("bash", "-n")
				cmd.Stdin = strings.NewReader(all.String())
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("seed %d (%s): %s", seed, fmtVars(vars), out)
				}
			}
			if len(raw.Vars) > 0 && len(seen) < 3 {
				t.Errorf("only %d different versions in 60 draws", len(seen))
			}
		})
	}
}

// What makes the lab teach: every check explains itself.
func TestTasksCoach(t *testing.T) {
	for _, raw := range allTasks {
		for _, c := range raw.Checks {
			if strings.TrimSpace(c.Why) == "" {
				t.Errorf("%s: check %q has no why", raw.ID, c.Name)
			}
		}
		if len(raw.Mistakes) == 0 && !raw.Manual {
			t.Errorf("%s: no mistakes to prove the checks with", raw.ID)
		}
	}
}

// Mock exams cover every domain, never reuse a name or a resource, and
// differ from the one before.
func TestPickExam(t *testing.T) {
	for seed := uint64(1); seed <= 300; seed++ {
		rng := rand.New(rand.NewPCG(seed, 1))
		p := &Progress{}
		tasks, e, err := pickExam(rng, p)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		domains, uses, names := map[string]int{}, map[string]string{}, map[string]string{}
		for _, task := range tasks {
			domains[task.Domain]++
			for _, u := range task.Uses {
				if uses[u] != "" {
					t.Fatalf("seed %d: %s and %s both use %s", seed, uses[u], task.ID, u)
				}
				uses[u] = task.ID
			}
			for _, v := range taskByID(task.ID).Vars {
				if v.Unique == "" {
					continue
				}
				key := v.Unique + "=" + e.Vars[task.ID][v.Name]
				if names[key] != "" {
					t.Fatalf("seed %d: %s and %s share %s", seed, names[key], task.ID, key)
				}
				names[key] = task.ID
			}
		}
		for d, n := range examQuota {
			if domains[d] != n {
				t.Fatalf("seed %d: %d tasks from %s, want %d", seed, domains[d], d, n)
			}
		}
		if _, err := e.tasks(); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		p.Exams = []ExamRecord{{IDs: e.IDs}}
		next, _, err := pickExam(rng, p)
		if err != nil {
			t.Fatal(err)
		}
		same := 0
		for _, task := range next {
			if contains(e.IDs, task.ID) {
				same++
			}
		}
		if same > len(next)/2 {
			t.Errorf("seed %d: %d of %d tasks are the same in the next exam", seed, same, len(next))
		}
	}
}

func TestDraw(t *testing.T) {
	l := VarList{
		{Name: "a", Pool: "user", Unique: "pool:user"}, {Name: "b", Pool: "user", Unique: "pool:user"},
		{Name: "n", Int: []int{10, 50, 20}}, {Name: "c", Calc: "@n@ * 16"},
		{Name: "r", Rows: []map[string]string{{"svc": "http", "port": "80"}}},
		{Name: "s", Text: "/srv/@a@{{if eq .svc \"http\"}}/web{{end}}"},
	}
	for seed := uint64(0); seed < 200; seed++ {
		v, err := l.draw(newRand(seed), taken{})
		if err != nil {
			t.Fatal(err)
		}
		if v["a"] == v["b"] || !contains([]string{"10", "30", "50"}, v["n"]) || v["s"] != "/srv/"+v["a"]+"/web" ||
			v["c"] != map[string]string{"10": "160", "30": "480", "50": "800"}[v["n"]] {
			t.Fatalf("seed %d: %v", seed, v)
		}
		again, _ := l.draw(newRand(seed), taken{})
		if fmtVars(v) != fmtVars(again) {
			t.Fatal("a seed must always give the same values")
		}
	}
	if _, err := render("@nope@", nil); err == nil {
		t.Error("an unknown placeholder must be an error")
	}
	if !applies("m=x|y, k!=z", map[string]string{"m": "y", "k": "a"}) || applies("k!=z", map[string]string{"k": "z"}) {
		t.Error("when conditions")
	}
}
