package main

import (
	"crypto/rand"
	"fmt"
)

type Trace struct {
	Provider, Mode, Tool, RunID string
	Status                      int
	Millis                      int64
}

type Input struct {
	Chart             *Packet `json:",omitempty"`
	Case              string
	Cutoff            int
	Admission, Suffix []Event
	Variant           *Variant `json:",omitempty"`
}

func input(c Case, t int) Input {
	ev := prefix(c.Events, t)
	a := prefix(ev, 0)
	return Input{Case: c.ID, Cutoff: t, Admission: a, Suffix: ev[len(a):]}
}

type Manifest struct {
	Hash, Engine string
	Result       Result
	Ablations    []Result
	WhatIf       *Result `json:",omitempty"`
}
type Run struct {
	Board                          *Board `json:",omitempty"`
	Investigation                  *Investigation
	SearchMode, AgentMode, Warning string
	Retrieval                      *Matches
	Citations                      []string
	ID, Backend                    string
	Input                          Input
	Branches                       [3]Manifest
	Gap                            *int
	Trace                          []Trace
	Snapshot, Source               string
	Mapping                        map[string]string
}

func compute(in Input, rule string) Manifest {
	ev := append(append([]Event{}, in.Admission...), in.Suffix...)
	m := Manifest{Hash: hash(in), Engine: engine, Result: simulate(ev, in.Cutoff, "", rule)}
	if changed, ok := in.Variant.apply(ev, in.Cutoff); ok {
		result := simulate(changed, in.Cutoff, "", rule)
		m.WhatIf = &result
	}
	if rule == "B" {
		for _, s := range vitals {
			m.Ablations = append(m.Ablations, simulate(ev, in.Cutoff, s, "B"))
		}
	}
	return m
}

func runID() string { var b [6]byte; rand.Read(b[:]); return fmt.Sprintf("%x", b) }

// The hosted coordinator evaluates the three fixed replay rules without creating workers.
func compare(c Case, t int, p Plan) Run {
	r := Run{ID: runID(), Backend: "Fly agent", Input: input(c, t), Snapshot: c.Snapshot, Source: c.Source, Mapping: provenance(c, t)}
	r.Input.Variant = p.variant()
	for i, rule := range []string{"A", "B", "C"} {
		r.Branches[i] = compute(r.Input, rule)
	}
	a, b := r.Branches[0].Result.Alert, r.Branches[1].Result.Alert
	if a != nil && b != nil {
		gap := a.At - b.At
		r.Gap = &gap
	}
	return r
}

func provenance(c Case, t int) map[string]string {
	if c.Mapping == nil {
		return nil
	}
	m := map[string]string{"Patient": c.Mapping["Patient"], "Encounter": c.Mapping["Encounter"]}
	for _, e := range prefix(c.Events, t) {
		m[e.ID] = c.Mapping[e.ID]
	}
	return m
}
