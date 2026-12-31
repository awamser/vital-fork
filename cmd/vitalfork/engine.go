package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"
)

const engine = "vf-1.2"
const revision = "dec01-r3"

var start = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

// The first three signals drive Rules A and B. Temperature and white cell count
// join them in Rule C, the charts and the similarity vector.
var signals = []string{"hr", "rr", "sbp", "temp", "wbc"}
var vitals = signals[:3]
var units = []string{"/min", "/min", "mm[Hg]", "Cel", "10*3/uL"}
var codes = []string{"8867-4", "9279-1", "8480-6", "8310-5", "6690-2"}

// Minutes after measurement before a reading is too old to use. Temperature and
// blood counts are taken less often than the monitored vital signs.
var freshness = map[string]int{"hr": 90, "rr": 90, "sbp": 90, "temp": 240, "wbc": 720}
var ids = []string{"f3a812", "c7b542", "e12af9", "a4de29", "b3891c", "d2617f"}
var labels = []string{"Index encounter", "Reference A", "Reference B", "Reference C", "Reference D", "Reference E"}

type Event struct {
	ID, Version, Signal, Code, Unit string
	Value                           float64
	Measured, Released              int
}
type Case struct {
	ID, Label, Source, Snapshot string
	Events                      []Event
	Mapping                     map[string]string
}

func encode(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
func hash(v any) string  { return fmt.Sprintf("%x", sha256.Sum256([]byte(encode(v)))) }
func stamp(t int) string { return start.Add(time.Duration(t) * time.Minute).Format(time.RFC3339) }
func scenario(n int) Case {
	c := Case{ID: ids[n], Label: labels[n], Source: "Fixture"}
	offsets := [][5]float64{{}, {1, 0, 0, 0.1, 0.4}, {0, 1, 0, 0.1, -0.5}, {0, 0, 5, -0.2, 0.8}, {-8, -3, 10, -1.2, -6}, {7, 4, -8, 0.5, 3}}
	for i, row := range [][3]float64{{80, 16, 125}, {90, 19, 120}, {102, 23, 116}, {108, 24, 108}, {121, 26, 102}, {125, 31, 95}} {
		for j, v := range row {
			if i > 0 {
				v += offsets[n][j]
			}
			m, r := i*60, i*60
			if m == 120 {
				r += 15
			}
			id := fmt.Sprintf("%s-%02d00", signals[j], 8+i)
			if n != 0 {
				id = c.ID + "-" + id
			}
			c.Events = append(c.Events, Event{id, "1", signals[j], codes[j], units[j], v, m, r})
		}
	}
	// The first reading of each signal is shared by all six visits.
	for i, x := range []struct {
		j, measured, released int
		value                 float64
	}{{3, 8, 15, 37.1}, {4, 10, 50, 9.8}, {3, 105, 110, 38.4}, {4, 145, 180, 14.2}, {3, 235, 250, 37.8}} {
		id := fmt.Sprintf("%s-%s", signals[x.j], start.Add(time.Duration(x.measured)*time.Minute).Format("1504"))
		if n != 0 {
			id = c.ID + "-" + id
		}
		if i > 1 {
			x.value = tenth(x.value + offsets[n][x.j])
		}
		c.Events = append(c.Events, Event{id, "1", signals[x.j], codes[x.j], units[x.j], x.value, x.measured, x.released})
	}
	c.Snapshot = hash(c.Events)[:16]
	return c
}
func prefix(events []Event, t int) []Event {
	out := []Event{}
	for _, e := range events {
		if e.Released <= t && e.Measured <= t {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Event) int {
		return cmp.Or(cmp.Compare(a.Released, b.Released), cmp.Compare(a.Measured, b.Measured), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Version, b.Version))
	})
	return slices.Compact(out)
}
func newer(a, b Event) bool {
	av, _ := strconv.Atoi(a.Version)
	bv, _ := strconv.Atoi(b.Version)
	return cmp.Or(cmp.Compare(a.Measured, b.Measured), cmp.Compare(a.Released, b.Released), cmp.Compare(av, bv), cmp.Compare(a.Version, b.Version), cmp.Compare(a.ID, b.ID)) > 0
}
func latest(events []Event, t int) map[string]Event {
	result := map[string]Event{}
	for _, e := range events {
		if e.Released > t || e.Measured > t || t-e.Measured > freshness[e.Signal] {
			continue
		}
		if b, ok := result[e.Signal]; !ok || newer(e, b) {
			result[e.Signal] = e
		}
	}
	return result
}

// Vital signs are compared with the admission batch. Temperature and white cell
// count arrive later, so their first released reading is the baseline.
func baseline(events []Event) map[string]Event {
	base := latest(events, 0)
	for _, e := range prefix(events, 720) {
		if _, ok := base[e.Signal]; !ok && !slices.Contains(vitals, e.Signal) {
			base[e.Signal] = e
		}
	}
	return base
}

// Keep one decimal place so stored differences do not carry floating point noise.
func tenth(v float64) float64 { return math.Round(v*10) / 10 }

type Alert struct {
	At       int
	Evidence []string
}
type Result struct {
	Rule, Excluded string
	Alert          *Alert
}

// Rule C uses the published SIRS limits. Systolic pressure is not a SIRS criterion.
func screens(value float64, signal string) bool {
	switch signal {
	case "hr":
		return value > 90
	case "rr":
		return value > 20
	case "temp":
		return value > 38 || value < 36
	case "wbc":
		return value > 12 || value < 4
	}
	return false
}
func passes(value, threshold float64, j int) bool {
	if j == 2 {
		return value <= threshold
	}
	return value >= threshold
}

var changes = [3]float64{20, 6, -15}

func simulate(events []Event, t int, excluded, rule string) Result {
	r := Result{Rule: rule, Excluded: excluded}
	ev := prefix(events, t)
	base := latest(ev, 0)
	for i, e := range ev {
		if i+1 < len(ev) && ev[i+1].Released == e.Released {
			continue
		}
		current := latest(ev, e.Released)
		var evidence []string
		votes := 0
		for j, s := range signals {
			x, ok := current[s]
			if !ok || s == excluded {
				continue
			}
			if rule == "C" {
				if screens(x.Value, s) {
					votes++
					evidence = append(evidence, x.ID)
				}
				continue
			}
			if j >= len(vitals) {
				continue
			}
			threshold := [3]float64{120, 30, 90}[j]
			if rule == "B" {
				a, ok := base[s]
				if !ok {
					continue
				}
				threshold = a.Value + changes[j]
			}
			if passes(x.Value, threshold, j) {
				votes++
				evidence = append(evidence, x.ID)
				if rule == "B" {
					evidence = append(evidence, base[s].ID)
				}
			}
		}
		if rule == "A" && votes >= 1 || rule != "A" && votes >= 2 {
			r.Alert = &Alert{e.Released, evidence}
			break
		}
	}
	return r
}
