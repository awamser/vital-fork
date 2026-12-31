package main

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestGolden(t *testing.T) {
	c := scenario(0)
	if !golden(c) {
		t.Fatal("wrong alert times")
	}
	for _, tc := range []struct {
		cut       int
		rule, sig string
		want      int
	}{{130, "A", "", -1}, {130, "B", "", -1}, {135, "A", "", -1}, {135, "B", "", 135}, {135, "B", "hr", -1}, {300, "B", "hr", 180}, {300, "B", "rr", 180}, {300, "B", "sbp", 135}, {300, "A", "", 240}, {130, "C", "", -1}, {135, "C", "", 135}, {300, "C", "temp", 135}} {
		a := simulate(c.Events, tc.cut, tc.sig, tc.rule)
		if tc.want < 0 && a.Alert != nil || tc.want >= 0 && (a.Alert == nil || a.Alert.At != tc.want) {
			t.Errorf("%+v got %+v", tc, a.Alert)
		}
		rev := slices.Clone(c.Events)
		slices.Reverse(rev)
		if encode(simulate(append(rev, rev...), tc.cut, tc.sig, tc.rule)) != encode(a) {
			t.Error("nondeterministic")
		}
	}
	if s := simulate(c.Events, 300, "", "C").Alert; strings.Join(s.Evidence, ",") != "hr-1000,rr-1000,temp-0945" {
		t.Fatal(s)
	}
	b := simulate(c.Events, 135, "", "B").Alert
	if strings.Join(b.Evidence, ",") != "hr-1000,hr-0800,rr-1000,rr-0800" {
		t.Fatal(b)
	}
}
func TestCorrectionsAndFreshness(t *testing.T) {
	c := scenario(0)
	ev := c.Events[6]
	ev.Value = 50
	ev.Version = "2"
	c.Events = append(c.Events, ev)
	if simulate(c.Events, 135, "", "B").Alert != nil {
		t.Error("version ignored")
	}
	ev.Version = "10"
	ev.Value = 110
	ev.Released = 136
	c.Events = append(c.Events, ev)
	if simulate(c.Events, 136, "", "B").Alert.At != 136 {
		t.Fatal("wrong release")
	}
	ev.Measured = 60
	ev.Released = 137
	ev.Value = 20
	c.Events = append(c.Events, ev)
	if latest(c.Events, 137)["hr"].Value != 110 || len(latest(c.Events, 391)) != 2 || len(latest(c.Events, 390)) != 5 {
		t.Fatal("stale value")
	}
}
func TestFHIR(t *testing.T) {
	for i, id := range ids {
		data, err := os.ReadFile("../../fixtures/" + id + ".json")
		if err != nil || string(data) != string(generate(i)) {
			t.Fatal("fixture drift", id)
		}
	}
	var b bundle
	json.Unmarshal(generate(0), &b)
	b.Type = "searchset"
	b.Entry = append(b.Entry, b.Entry[2])
	c, err := importCase([]byte(encode(b)), "File")
	if err != nil || !golden(c) {
		t.Fatal(err)
	}
	b.Entry[len(b.Entry)-1].Resource = []byte(strings.Replace(string(b.Entry[2].Resource), `"value": 80`, `"value": 90`, 1))
	if _, _, err := parseBundle([]byte(encode(b))); err == nil {
		t.Fatal("duplicate conflict accepted")
	}
	b.Entry[len(b.Entry)-1].Resource = []byte(strings.Replace(string(b.Entry[len(b.Entry)-1].Resource), `"versionId": "1"`, `"versionId": "2"`, 1))
	if ev, _, err := parseBundle([]byte(encode(b))); err != nil || len(ev) != 24 {
		t.Fatal("corrected version", err)
	}
	raw := string(generate(0))
	for _, pair := range [][2]string{{"/min", "kg"}, {`"unit": "/min"`, `"unit": ""`}, {"effectiveDateTime", "x"}, {"issued", "x"}, {"Patient/patient-f3a812", "Patient/other"}, {"urn:vitalfork:synthetic", "untrusted"}, {`"value": 80`, `"value": 81`}, {`"type": "collection"`, `"link":[{"relation":"next"}],"type":"collection"`}} {
		if _, err = importCase([]byte(strings.ReplaceAll(raw, pair[0], pair[1])), "File"); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
	raw = strings.ReplaceAll(raw, `"reference": "Patient/`, `"reference": "https://synthetic.invalid/fhir/Patient/`)
	raw = strings.ReplaceAll(raw, "08:00:00Z", "02:00:00-06:00")
	if _, err = importCase([]byte(raw), "File"); err != nil {
		t.Error(err)
	}
}
func collection() []Case {
	var cc []Case
	for i := range ids {
		cc = append(cc, scenario(i))
	}
	return cc
}
func TestVector(t *testing.T) {
	ctx := context.Background()
	cc := collection()
	search := func(cases []Case) *Search {
		l := &Local{}
		vs := vectors(cases)
		l.Seed(ctx, "x", vs)
		l.Seed(ctx, "x", vs)
		if len(l.sets["x"]) != len(vs) {
			t.Error("duplicate vectors")
		}
		return &Search{Store: l, Cases: cases, Namespace: "x"}
	}
	s := search(cc)
	m := s.find(ctx, cc[0], 135, 3)
	if len(m.Hits) != 3 {
		t.Fatal(m.Message)
	}
	for i, h := range m.Hits {
		if h.ID != ids[i+1] || len(h.Events) != 12 {
			t.Error("ordering or future events")
		}
	}
	for i, d := range []float64{1, 0, 0, 0.1, 0} {
		if m.Hits[0].Diff[i+10].Delta != d {
			t.Error("wrong difference")
		}
	}
	rewind := s.find(ctx, cc[0], 130, 3)
	if rewind.At != 120 || len(rewind.Hits[0].Events) != 9 {
		t.Error("rewind")
	}
	for _, c := range cc {
		for _, h := range s.find(ctx, c, 135, 3).Hits {
			if h.ID == c.ID {
				t.Error("self match")
			}
		}
	}
	altered := collection()
	for _, c := range altered {
		for i := range c.Events {
			if c.Events[i].Released > 135 {
				c.Events[i].Value += 110
				c.Events[i].ID = "later"
			}
		}
	}
	if encode(search(altered).find(ctx, altered[0], 135, 3)) != encode(m) {
		t.Fatal("future leak")
	}
	v, _ := vector(cc[0], 135)
	w, _ := vector(altered[0], 135)
	if v != w {
		t.Error("prefix influence")
	}
	if _, ok := vector(Case{Events: cc[0].Events[1:]}, 135); ok {
		t.Error("missing admission")
	}
	if _, ok := vector(cc[0], 405); ok {
		t.Error("stale")
	}
	if h, _ := s.Store.Query(ctx, "y", v, 3); len(h) > 0 {
		t.Error("namespace")
	}
	bad := search(cc)
	bad.Cases[1].Events[3].Value++
	if len(bad.find(ctx, cc[0], 135, 3).Hits) != 2 {
		t.Error("stale result accepted")
	}
}

type Local struct{ sets map[string]map[string]Vector }

func (l *Local) Seed(_ context.Context, ns string, vs []Vector) error {
	if l.sets == nil {
		l.sets = map[string]map[string]Vector{}
	}
	if l.sets[ns] == nil {
		l.sets[ns] = map[string]Vector{}
	}
	for _, v := range vs {
		l.sets[ns][v.ID] = v
	}
	return nil
}
func (l *Local) Query(_ context.Context, ns string, q Vector, k int) ([]Vector, error) {
	var out []Vector
	for _, v := range l.sets[ns] {
		if v.Meta.Minute == q.Meta.Minute && v.Meta.Version == q.Meta.Version && v.Meta.Case != q.Meta.Case {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b Vector) int {
		return cmp.Or(cmp.Compare(distance(q, a), distance(q, b)), cmp.Compare(a.ID, b.ID))
	})
	return out[:min(k, len(out))], nil
}

type fakeSprites struct {
	in      Input
	deleted sync.Map
	created sync.Map
}

func (f *fakeSprites) Exec(ctx context.Context, name, stdin string, args ...string) ([]byte, error) {
	if name == templateName {
		return nil, json.Unmarshal([]byte(stdin), &f.in)
	}
	return nil, os.ErrInvalid
}
func (*fakeSprites) Checkpoint(context.Context, string) (string, error) { return "v1", nil }
func (f *fakeSprites) Destroy(_ context.Context, name string) error {
	f.deleted.Store(name, true)
	return nil
}
func TestScreenLimits(t *testing.T) {
	for _, tc := range []struct {
		signal string
		value  float64
		want   bool
	}{{"hr", 90, false}, {"hr", 91, true}, {"rr", 20, false}, {"rr", 21, true}, {"temp", 38, false}, {"temp", 38.1, true}, {"temp", 36, false}, {"temp", 35.9, true}, {"wbc", 12, false}, {"wbc", 12.1, true}, {"wbc", 4, false}, {"wbc", 3.9, true}, {"sbp", 60, false}} {
		if screens(tc.value, tc.signal) != tc.want {
			t.Error(tc)
		}
	}
	c := scenario(0)
	if latest(c.Events, 179)["wbc"].Value != 9.8 || latest(c.Events, 180)["wbc"].Value != 14.2 || latest(c.Events, 49)["wbc"].ID != "" {
		t.Error("blood count visible at the wrong time")
	}
	if recognized(c, 269) != nil || *recognized(c, 270) != 270 || recognized(scenario(1), 720) != nil {
		t.Error("recognition note visible at the wrong time")
	}
}
func TestMissingSignal(t *testing.T) {
	c := scenario(0)
	ev := slices.DeleteFunc(c.Events, func(e Event) bool { return e.Signal == "rr" })
	b := simulate(ev, 300, "", "B")
	if b.Alert == nil || b.Alert.At != 180 {
		t.Fatal("missing signal incorrectly counted")
	}
	if got := simulate(ev, 300, "hr", "B"); got.Alert != nil {
		t.Fatal("one vote fired B")
	}
}
