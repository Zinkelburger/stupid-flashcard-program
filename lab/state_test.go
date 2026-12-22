package main

import (
	"os"
	"testing"
	"time"
)

func testHome(t *testing.T) {
	t.Setenv("RHCSA_LAB_HOME", t.TempDir())
	if err := os.MkdirAll(labHome(), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A second terminal must not undo what the first one did.
func TestSessionTwoTerminals(t *testing.T) {
	testHome(t)
	(&Session{TaskID: "tools-grep", Nonce: "a", Started: time.Now()}).replace()
	a, b := loadSession(), loadSession()

	b.Hints = 2
	b.save()
	if !a.refresh() || a.Hints != 2 {
		t.Errorf("the hint from the other terminal is not seen: %+v", a)
	}

	b = &Session{Exam: &ExamState{Minutes: 100, Started: time.Now()}}
	b.replace()
	a.save()
	endTask(a)
	if loadSession().Exam == nil {
		t.Error("a stale terminal wiped out the exam")
	}
	if a.refresh() {
		t.Error("the task is over but refresh says it goes on")
	}
	if !b.refresh() {
		t.Error("the exam does not recognise itself after a round trip")
	}
}

func TestInterruptedSetupIsStale(t *testing.T) {
	testHome(t)
	raw := taskByID("tools-grep")
	vars, _, err := raw.drawFresh(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{TaskID: raw.ID, Nonce: "a", Vars: vars}
	if _, err := s.task(); err != errStale {
		t.Errorf("a task without a start time: %v", err)
	}
	s.Started = time.Now()
	if _, err := s.task(); err != nil {
		t.Error(err)
	}
}

func TestProgressDamaged(t *testing.T) {
	testHome(t)
	if _, err := readProgress(); err != nil {
		t.Errorf("no progress yet: %v", err)
	}
	p := loadProgress()
	p.record("tools-grep", gradeGood, time.Minute)
	p.save()
	p.save()
	if err := os.WriteFile(progressPath(), []byte(`{"tasks": {"tools`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readProgress(); err == nil {
		t.Error("a damaged file is taken for an empty one")
	}
	if err := os.Rename(progressPath()+".bak", progressPath()); err != nil {
		t.Fatal(err)
	}
	if q, err := readProgress(); err != nil || q.Tasks["tools-grep"] == nil {
		t.Errorf("the backup is no use: %v", err)
	}
}

func TestPractisingAhead(t *testing.T) {
	p := &Progress{Tasks: map[string]*TaskProgress{}}
	tp := p.record("x", gradeGood, time.Minute)
	due := tp.Due
	for range 3 {
		p.record("x", gradeGood, time.Minute)
	}
	if tp.IntervalDays != 2 || !tp.Due.Equal(due) || tp.Passes != 4 {
		t.Errorf("passing again the same evening moved the review: %+v", tp)
	}
	tp.Due = time.Now().Add(-time.Minute)
	if p.record("x", gradeGood, time.Minute); tp.IntervalDays != 5 {
		t.Errorf("the review itself: %+v", tp)
	}
	p.record("x", gradeAgain, 0)
	if p.record("x", gradeGood, 0); tp.IntervalDays != 2 {
		t.Errorf("passed right after a failure: %+v", tp)
	}
}
