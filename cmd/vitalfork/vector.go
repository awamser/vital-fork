package main

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
)

const feature = "deltas-v2"

// Five signals at three times.
const dimensions = 15

type Meta struct {
	Case    string `json:"case"`
	Minute  int    `json:"minute"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}
type Vector struct {
	ID     string              `json:"id"`
	Values [dimensions]float64 `json:"values"`
	Meta   Meta                `json:"metadata"`
}

func vector(c Case, t int) (Vector, bool) {
	if t < 120 || t > 720 || t%15 != 0 {
		return Vector{}, false
	}
	ev := prefix(c.Events, t)
	admit := baseline(ev)
	v := Vector{ID: hash([]any{c.ID, t, feature})[:32], Meta: Meta{c.ID, t, feature, hash(ev)[:24]}}
	for i, at := range []int{t - 60, t - 30, t} {
		current := latest(ev, at)
		for j, s := range signals {
			a, ok := admit[s]
			x, found := current[s]
			if !ok || !found {
				return Vector{}, false
			}
			v.Values[len(signals)*i+j] = tenth(x.Value-a.Value) / [...]float64{20, 6, 15, 1, 4}[j]
		}
	}
	return v, true
}
func vectors(cases []Case) []Vector {
	var out []Vector
	for _, c := range cases {
		for t := 120; t <= 720; t += 15 {
			if v, ok := vector(c, t); ok {
				out = append(out, v)
			}
		}
	}
	return out
}
func distance(a, b Vector) float64 {
	var d float64
	for i, x := range a.Values {
		dx := x - b.Values[i]
		d += dx * dx
	}
	return math.Sqrt(d)
}

type TrajectoryStore interface {
	Query(context.Context, string, Vector, int) ([]Vector, error)
}
type Difference struct {
	At                int
	Active, Reference Event
	Delta             float64
}
type Match struct {
	ID, Label string
	Distance  float64
	Events    []Event
	Diff      []Difference
}
type Matches struct {
	At      int
	Message string
	Hits    []Match
}
type Search struct {
	Store     TrajectoryStore
	Namespace string
	Cases     []Case
	cache     sync.Map
}

func (s *Search) find(ctx context.Context, c Case, cursor, k int) Matches {
	t := cursor / 15 * 15
	out := Matches{At: t, Hits: []Match{}}
	q, ok := vector(c, t)
	if !ok {
		out.Message = "No complete window. Search starts at 10:00 and requires fresh readings at all three samples."
		return out
	}
	key := hash([]any{s.Namespace, revision, fmt.Sprintf("%T", s.Store), q.Meta, k})
	if a, ok := s.cache.Load(key); ok {
		return a.(Matches)
	}
	hits, err := s.Store.Query(ctx, s.Namespace, q, k)
	if err != nil {
		out.Message = "Retrieval unavailable. Check the trajectory connector and index."
		return out
	}
	seen := map[string]bool{}
	for _, h := range hits {
		for _, ref := range s.Cases {
			if ref.ID == c.ID || seen[ref.ID] || ref.ID != h.Meta.Case {
				continue
			}
			v, ok := vector(ref, t)
			if !ok || v.Meta != h.Meta || v.ID != h.ID {
				continue
			}
			seen[ref.ID] = true
			m := Match{ID: ref.ID, Label: ref.Label, Distance: distance(q, v), Events: prefix(ref.Events, t)}
			for _, at := range []int{t - 60, t - 30, t} {
				a, b := latest(c.Events, at), latest(ref.Events, at)
				for _, sig := range signals {
					m.Diff = append(m.Diff, Difference{at, a[sig], b[sig], tenth(b[sig].Value - a[sig].Value)})
				}
			}
			out.Hits = append(out.Hits, m)
		}
	}
	slices.SortFunc(out.Hits, func(a, b Match) int { return cmp.Compare(a.Distance, b.Distance) })
	if len(out.Hits) != k {
		out.Message = fmt.Sprintf("Only %d verified matches. Missing, stale or incomplete windows omitted.", len(out.Hits))
		return out
	}
	s.cache.Store(key, out)
	return out
}
