package main

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

type reply struct {
	Run     *Run
	Events  []Event
	Rules   []Result
	Matches Matches
	Notice  string
}

func askAt(t *testing.T, a *App, minute int, question, previous string) reply {
	t.Helper()
	raw := replay(t, a, &Request{Case: ids[0], Cursor: minute, Preferred: "Compare", Question: question, Previous: previous})
	var x reply
	if err := json.Unmarshal([]byte(raw), &x); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "privateMarker") {
		t.Fatal("raw question in persisted response")
	}
	if minute < 135 && (strings.Contains(raw, "hr-1000") || strings.Contains(raw, "rr-1000") || strings.Contains(raw, "sbp-1000")) {
		t.Fatal("future reading exposed")
	}
	return x
}

func TestInvestigate(t *testing.T) {

	dir := t.TempDir()
	a := testApp(t, dir)
	x := askAt(t, a, 135, "What's changed since admission? privateMarker", "")
	inv := x.Run.Investigation
	if len(inv.Changes) != 5 {
		t.Fatal(inv)
	}
	for j, want := range []float64{22, 7, -9} {
		change := inv.Changes[j]
		if change.Delta != want || change.Qualifies != (j != 2) || change.Current.Released != 135 {
			t.Fatal(change)
		}
	}
	if temp := inv.Changes[3]; temp.Delta != 1.3 || !temp.Qualifies || inv.Changes[4].Delta != 0 || inv.Changes[4].Qualifies {
		t.Fatal(inv.Changes)
	}
	if _, _, err := tool(nil, *x.Run, "admission_changes", "{}"); err != nil {
		t.Fatal(err)
	}
	y := askAt(t, a, 135, "Find five other patients who looked similar at this point in their encounter.", x.Run.ID)
	if len(y.Matches.Hits) != 5 || y.Matches.Hits[0].ID != ids[1] || y.Matches.Hits[4].ID == ids[0] {
		t.Fatal("incorrect matches")
	}
	if z := askAt(t, a, 135, "Show me the top two", y.Run.ID); len(z.Matches.Hits) != 2 {
		t.Fatal(z.Notice)
	}
	const immediate = "What if the 10:00 observations had arrived immediately?"
	z := askAt(t, a, 135, immediate, "")
	s := z.Run.Investigation.Scenario
	if s == nil || s.Rules[1].Alert.At != 120 || z.Rules[1].Alert.At != 135 || encode(x.Events) != encode(z.Events) || z.Run.Branches[1].WhatIf.Alert.At != 120 {
		t.Fatal(z.Run.Investigation)
	}
	if _, _, err := tool(nil, *z.Run, "simulate_release", `{"delay":10}`); err == nil {
		t.Fatal("accepted parameter override")
	}
	if w := askAt(t, a, 135, "Why?", z.Run.ID); !strings.Contains(w.Run.Investigation.Text, "+22") || w.Run.Investigation.Scenario.Hash != s.Hash {
		t.Fatal(w.Run.Investigation)
	}
	late := askAt(t, a, 135, "What about 30 minutes?", z.Run.ID)
	if sim := late.Run.Investigation.Scenario; len(sim.Events) != 9 || sim.Rules[1].Alert != nil {
		t.Fatal(sim)
	}
	early := askAt(t, a, 130, immediate, z.Run.ID)
	if early.Run.Investigation.Scenario != nil || len(early.Events) != 9 || early.Run.Branches[1].WhatIf != nil {
		t.Fatal("premature simulation")
	}
	if w := askAt(t, a, 130, "What about 30 minutes?", z.Run.ID); w.Run != nil || w.Notice == "" {
		t.Fatal("follow-up crossed cutoff")
	}
	late = askAt(t, a, 300, "What if the 10:00 batch arrived 30 minutes late?", "")
	if late.Run.Investigation.Scenario.Rules[1].Alert.At != 150 {
		t.Fatal("wrong release time")
	}
	omit := askAt(t, a, 300, "Show me when the first alert would have occurred without heart rate data.", "")
	o := omit.Run.Investigation.Scenario
	if o.Rules[1].Alert.At != 180 || o.Rules[0].Alert.At != 300 || !strings.Contains(omit.Run.Investigation.Text, "45 min later") {
		t.Fatal(omit.Run.Investigation)
	}
	for _, e := range o.Events {
		if e.Signal == "hr" {
			t.Fatal(e)
		}
	}
	if w := askAt(t, a, 300, "What about blood pressure instead?", omit.Run.ID); w.Run.Investigation.Scenario.Rules[1].Alert.At != 135 {
		t.Fatal(w.Run.Investigation)
	}
	if w := askAt(t, a, 300, "Why?", omit.Run.ID); !strings.Contains(w.Run.Investigation.Text, "systolic blood pressure") {
		t.Fatal(w.Run.Investigation)
	}
	noTemp := askAt(t, a, 135, "What if temperature were missing?", "")
	if n := noTemp.Run.Investigation; n.Scenario.Rules[1].Alert.At != 135 || n.Scenario.Rules[2].Alert.At != 135 || !strings.Contains(n.Text, "Rule C would be met at 10:15") {
		t.Fatal(n)
	}
	if w := askAt(t, a, 300, "When were possible sepsis signs available?", ""); w.Run == nil || !strings.Contains(w.Run.Investigation.Text, "does not establish sepsis") {
		t.Fatal(w.Notice)
	}
	a.db.Close()
	b := testApp(t, dir)
	var saved reply
	raw := replay(t, b, &Request{Case: ids[0], Cursor: 300, Preferred: "Compare", Run: omit.Run.ID})
	if err := json.Unmarshal([]byte(raw), &saved); err != nil || encode(saved.Run) != encode(omit.Run) {
		t.Fatal("saved scenario changed", err)
	}
}
func TestQuestionLimits(t *testing.T) {
	for _, q := range []string{"What is the diagnosis?", "Find six similar visits", "What if they arrived 121 minutes late?", "Remove HR and RR", "What if the 11:00 readings arrived immediately?", "How about 09:75?", "Should we treat this?", "Diagnose sepsis", "What if the temperature arrived 30 minutes late?", "hello"} {
		if _, notice := interpret(Request{Cursor: 135, Question: q}, nil); notice == "" {
			t.Errorf("accepted %q", q)
		}
	}
}
func TestOutdatedDataSetAside(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	run := askAt(t, a, 135, "What changed since admission?", "").Run.ID
	a.db.Close()
	if b := testApp(t, dir); len(replayHistory(t, b)) != 1 {
		t.Fatal("current database was reset")
	} else if _, err := b.db.Exec("UPDATE active SET snapshot=(SELECT snapshot FROM active WHERE id=?) WHERE id=?", ids[1], ids[0]); err != nil {
		t.Fatal(err)
	}
	b := testApp(t, dir)
	if len(b.cases) != 6 || len(replayHistory(t, b)) != 0 {
		t.Fatal("outdated runs mixed with new data")
	}
	kept, _ := filepath.Glob(filepath.Join(dir, "vitalfork-before-*.sqlite"))
	if len(kept) != 1 {
		t.Fatal(kept)
	}
	old, err := sql.Open(driverName, kept[0])
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	var id string
	if err := old.QueryRow("SELECT id AS data FROM runs").Scan(&id); err != nil || id != run {
		t.Fatal("previous runs were not kept", err)
	}
}
func TestDeploymentReset(t *testing.T) {
	dir := t.TempDir()
	for round := 1; round <= 2; round++ {
		a := testApp(t, dir)
		askAt(t, a, 135, "What changed since admission?", "")
		if err := requestReset(dir); err != nil {
			t.Fatal(err)
		}
		// The version still running keeps its runs until it is replaced.
		if len(replayHistory(t, a)) != 1 {
			t.Fatal("running service lost its database")
		}
		a.db.Close()
		if err := applyReset(dir); err != nil {
			t.Fatal(err)
		}
		if b := testApp(t, dir); len(b.cases) != 6 || len(replayHistory(t, b)) != 0 {
			t.Fatal("saved runs survived the reset")
		}
		if kept, _ := filepath.Glob(filepath.Join(dir, "vitalfork-before-*.sqlite")); len(kept) != round {
			t.Fatal(kept)
		}
	}
	// An ordinary restart keeps saved runs.
	a := testApp(t, dir)
	askAt(t, a, 135, "What changed since admission?", "")
	a.db.Close()
	if err := applyReset(dir); err != nil {
		t.Fatal(err)
	}
	if len(replayHistory(t, testApp(t, dir))) != 1 {
		t.Fatal("restart reset the database")
	}
}
func replayHistory(t *testing.T, a *App) []History {
	t.Helper()
	h, err := a.db.history(getCase(a.cases, ids[0]).Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
