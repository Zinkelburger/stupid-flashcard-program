package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"time"
)

// TaskProgress is the spaced-repetition state of one task.
type TaskProgress struct {
	Reps         int       `json:"reps"`          // passes in a row
	IntervalDays float64   `json:"interval_days"` // gap before the next review
	Ease         float64   `json:"ease"`
	Due          time.Time `json:"due"`
	LastSeen     time.Time `json:"last_seen"`
	LastGrade    string    `json:"last_grade"`
	Passes       int       `json:"passes"`
	Fails        int       `json:"fails"`
	BestSeconds  int       `json:"best_seconds,omitempty"`
}

// ExamRecord is one finished mock exam.
type ExamRecord struct {
	When    time.Time `json:"when"`
	Score   int       `json:"score"` // out of 300
	Passed  int       `json:"passed"`
	Total   int       `json:"total"`
	Minutes int       `json:"minutes"`
	Failed  []string  `json:"failed,omitempty"`
	Partial int       `json:"partial,omitempty"` // the score with credit for part of a task
	Over    bool      `json:"over,omitempty"`    // submitted after the time limit
	IDs     []string  `json:"ids,omitempty"`
}

func (e ExamRecord) pass() bool { return e.Score >= passMark && !e.Over }

type Progress struct {
	Tasks map[string]*TaskProgress     `json:"tasks"`
	Exams []ExamRecord                 `json:"exams,omitempty"`
	Seen  map[string]map[string]string `json:"seen,omitempty"` // each task's latest values, to vary them
}

func loadProgress() *Progress {
	p, err := readProgress()
	if err != nil {
		die("your progress cannot be read, and going on would overwrite it: %v\nFix or remove %s. The version before the last change is in %s.bak.", err, progressPath(), progressPath())
	}
	return p
}

func readProgress() (*Progress, error) {
	p := &Progress{}
	if err := readJSON(progressPath(), p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if p.Tasks == nil {
		p.Tasks = map[string]*TaskProgress{}
	}
	if p.Seen == nil {
		p.Seen = map[string]map[string]string{}
	}
	return p, nil
}

func (p *Progress) save() {
	if old, err := os.ReadFile(progressPath()); err == nil && json.Valid(old) {
		os.WriteFile(progressPath()+".bak", old, 0o644)
	}
	if err := writeJSON(progressPath(), p); err != nil {
		die("saving progress: %v", err)
	}
}

// passMark is what third parties report for EX200; Red Hat does not publish it.
const passMark = 210

// Grades. "again": failed or needed the solution. "hard": passed with hints
// or far over the time budget. "good": passed unaided in time.
const (
	gradeAgain = "again"
	gradeHard  = "hard"
	gradeGood  = "good"
)

// record applies a grade and schedules the next review.
func (p *Progress) record(id, grade string, took time.Duration) *TaskProgress {
	tp := p.Tasks[id]
	if tp == nil {
		tp = &TaskProgress{Ease: 2.3}
		p.Tasks[id] = tp
	}
	now := time.Now()
	// Passing again before the review is due shows little: it counts as a
	// pass, but the review stays where it is.
	ahead := grade != gradeAgain && tp.Reps > 0 && now.Before(tp.Due)
	tp.LastSeen = now
	tp.LastGrade = grade
	switch {
	case ahead:
		tp.Passes++
	case grade == gradeAgain:
		tp.Fails++
		tp.Reps = 0
		tp.IntervalDays = 0
		tp.Ease = math.Max(1.5, tp.Ease-0.2)
		tp.Due = now.Add(10 * time.Minute)
	case grade == gradeHard:
		tp.Passes++
		tp.Reps++
		tp.Ease = math.Max(1.5, tp.Ease-0.1)
		tp.IntervalDays = math.Max(1, tp.IntervalDays*1.2)
		tp.Due = dueAfter(now, tp.IntervalDays)
	default:
		tp.Passes++
		tp.Reps++
		switch tp.Reps {
		case 1:
			tp.IntervalDays = 2
		case 2:
			tp.IntervalDays = 5
		default:
			tp.IntervalDays = math.Min(60, tp.IntervalDays*tp.Ease)
		}
		tp.Ease = math.Min(2.8, tp.Ease+0.05)
		tp.Due = dueAfter(now, tp.IntervalDays)
	}
	if grade != gradeAgain && took > 0 {
		if s := int(took.Seconds()); tp.BestSeconds == 0 || s < tp.BestSeconds {
			tp.BestSeconds = s
		}
	}
	return tp
}

// dueAfter schedules for the start of the day that many days ahead, so a
// review due "in 2 days" is ready whenever you sit down that day.
func dueAfter(now time.Time, days float64) time.Time {
	d := int(math.Round(days))
	if d < 1 {
		d = 1
	}
	y, m, day := now.Date()
	return time.Date(y, m, day+d, 4, 0, 0, 0, now.Location())
}

func (p *Progress) stage(id string) string {
	tp := p.Tasks[id]
	switch {
	case tp == nil:
		return "new"
	case tp.Reps == 0:
		return "failing"
	case tp.IntervalDays >= 7:
		return "solid"
	default:
		return "learning"
	}
}

// next picks what to practise: reviews that are due (oldest first), then the
// first task never tried. reason says which.
func (p *Progress) next(skip map[string]bool) (t *Task, reason string) {
	now := time.Now()
	var due []*Task
	for _, t := range allTasks {
		if tp := p.Tasks[t.ID]; tp != nil && !tp.Due.After(now) && !skip[t.ID] {
			due = append(due, t)
		}
	}
	if len(due) > 0 {
		sort.SliceStable(due, func(i, j int) bool { return p.Tasks[due[i].ID].Due.Before(p.Tasks[due[j].ID].Due) })
		return due[0], "review"
	}
	for _, t := range allTasks {
		if p.Tasks[t.ID] == nil && !skip[t.ID] {
			return t, "new"
		}
	}
	return nil, ""
}

// soonest returns the task whose review comes up first (for practising ahead).
func (p *Progress) soonest(skip map[string]bool) *Task {
	var best *Task
	for _, t := range allTasks {
		tp := p.Tasks[t.ID]
		if tp == nil || skip[t.ID] {
			continue
		}
		if best == nil || tp.Due.Before(p.Tasks[best.ID].Due) {
			best = t
		}
	}
	return best
}

func (p *Progress) counts() (newN, failing, learning, solid, due int) {
	now := time.Now()
	for _, t := range allTasks {
		switch p.stage(t.ID) {
		case "new":
			newN++
		case "failing":
			failing++
		case "learning":
			learning++
		case "solid":
			solid++
		}
		if tp := p.Tasks[t.ID]; tp != nil && !tp.Due.After(now) {
			due++
		}
	}
	return
}

func cmdStats() {
	p := loadProgress()
	newN, failing, learning, solid, due := p.counts()
	total := len(allTasks)
	fmt.Printf("%s  %d tasks: %s solid, %d learning, %s failing, %d not tried. %s due now.\n\n",
		bold("Progress"), total, green(fmt.Sprint(solid)), learning, red(fmt.Sprint(failing)), newN, bold(fmt.Sprint(due)))
	fmt.Printf("  %-22s %5s %8s %8s %6s\n", "", "solid", "learning", "failing", "new")
	for _, d := range domainOrder {
		var c [4]int
		for _, t := range allTasks {
			if t.Domain != d {
				continue
			}
			switch p.stage(t.ID) {
			case "solid":
				c[0]++
			case "learning":
				c[1]++
			case "failing":
				c[2]++
			default:
				c[3]++
			}
		}
		fmt.Printf("  %-22s %5d %8d %8d %6d\n", domainNames[d], c[0], c[1], c[2], c[3])
	}
	fmt.Println()
	if len(p.Exams) == 0 {
		fmt.Println("Mock exams: none yet (`rhcsa-lab exam`).")
	} else {
		fmt.Println(fmt.Sprintf("Mock exams (pass mark %d/300, within the time limit):", passMark))
		for _, e := range p.Exams {
			verdict := red("fail")
			if e.pass() {
				verdict = green("pass")
			}
			late := ""
			if e.Over {
				late = yellow(", over the time limit")
			}
			fmt.Printf("  %s  %3d/300 %s  %d of %d tasks, %d min%s\n", e.When.Format("2006-01-02"), e.Score, verdict, e.Passed, e.Total, e.Minutes, late)
		}
	}
	passes := 0
	for _, e := range p.Exams {
		if e.pass() {
			passes++
		}
	}
	fmt.Println()
	switch {
	case solid == total && passes >= 2:
		fmt.Println(green("Every task is solid and you have passed two mock exams. Book the exam."))
	case newN > 0:
		fmt.Printf("Next: work through the %d tasks you have not tried (`rhcsa-lab`).\n", newN)
	case solid < total:
		fmt.Printf("Next: keep reviewing until all %d tasks are solid (%d to go), then run mock exams.\n", total, total-solid)
	default:
		fmt.Printf("Next: pass two mock exams (`rhcsa-lab exam`). Passed so far: %d.\n", passes)
	}
}

func cmdList() {
	p := loadProgress()
	for _, d := range domainOrder {
		fmt.Println(bold(domainNames[d]))
		for _, t := range allTasks {
			if t.Domain != d {
				continue
			}
			st := p.stage(t.ID)
			when := ""
			if tp := p.Tasks[t.ID]; tp != nil {
				when = "due " + fmtDue(tp.Due)
			}
			mark := map[string]string{"new": dim("new     "), "failing": red("failing "), "learning": yellow("learning"), "solid": green("solid   ")}[st]
			extra := ""
			if t.Extra {
				extra = dim(" (beyond the objectives)")
			}
			fmt.Printf("  %s  %-22s %s%s  %s\n", mark, t.ID, t.Title, extra, dim(when))
		}
	}
}
