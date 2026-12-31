package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Supplemental R4 resources are compiled in, never accepted from chat or a file upload.
// Only the index fixture has a supplementary chart.
//
//go:embed clinical.json
var supplement []byte

type Fact struct {
	ID, Kind, Section, Title, Text string
	Measured, Released             int
}

func parseChart(b []byte) ([]Fact, error) {
	var entries bundle
	if json.Unmarshal(b, &entries) != nil || entries.ResourceType != "Bundle" || entries.Type != "collection" || len(entries.Entry) == 0 {
		return nil, fmt.Errorf("invalid chart")
	}
	var facts []Fact
	seen := map[string]bool{}
	for _, entry := range entries.Entry {
		var r struct {
			ResourceType, ID, Status, EffectiveDateTime, Issued, Conclusion, ValueString string
			Code                                                                         struct{ Text string }
			Category                                                                     []struct{ Text string }
			Subject, Encounter                                                           ref
		}
		if json.Unmarshal(entry.Resource, &r) != nil || r.Status != "final" || !validID.MatchString(r.ID) || seen[r.ID] || r.Subject.Reference != "Patient/patient-"+ids[0] || r.Encounter.Reference != "Encounter/encounter-"+ids[0] || len(r.Category) != 1 || r.Code.Text == "" {
			return nil, fmt.Errorf("invalid synthetic resource")
		}
		m, e1 := minute(r.EffectiveDateTime)
		t, e2 := minute(r.Issued)
		text := r.ValueString
		if r.ResourceType == "DiagnosticReport" {
			text = r.Conclusion
		} else if r.ResourceType != "Observation" {
			return nil, fmt.Errorf("invalid evidence type")
		}
		if e1 != nil || e2 != nil || m > t || text == "" {
			return nil, fmt.Errorf("invalid evidence timeline")
		}
		facts = append(facts, Fact{r.ID, r.ResourceType, r.Category[0].Text, r.Code.Text, text, m, t})
		seen[r.ID] = true
	}
	return facts, nil
}

var notes = func() []Fact {
	f, err := parseChart(supplement)
	if err != nil {
		panic(err)
	}
	return f
}()

// The minute the fictional care team first documents a concern for sepsis. Nil
// until that note is released, and for visits without a supplementary chart.
func recognized(c Case, t int) *int {
	for _, f := range chartAt(c, t) {
		if f.ID == "recognition" {
			return &f.Released
		}
	}
	return nil
}

func chartAt(c Case, t int) []Fact {
	out := []Fact{}
	if c.ID == ids[0] && c.Source == "Fixture" {
		for _, f := range notes {
			if f.Released <= t {
				out = append(out, f)
			}
		}
	}
	return out
}

type Peer struct {
	ID, Label  string
	At         int
	Difference [5]float64
}
type Packet struct {
	Facts []Fact
	Peers []Peer
}

func packet(c Case, t int, m Matches) *Packet {
	p := &Packet{Facts: chartAt(c, t), Peers: []Peer{}}
	for _, h := range m.Hits {
		x := Peer{ID: h.ID, Label: h.Label, At: m.At}
		for j, d := range h.Diff[len(h.Diff)-len(signals):] {
			x.Difference[j] = d.Delta
		}
		p.Peers = append(p.Peers, x)
	}
	return p
}
func readings(in Input) []Fact {
	out := slices.Clone(in.Chart.Facts)
	for _, group := range [][]Event{in.Admission, in.Suffix} {
		for _, e := range group {
			section := "Vitals"
			if e.Signal == "wbc" {
				section = "Lab"
			}
			out = append(out, Fact{e.ID, "Observation", section, signalName[e.Signal], fmt.Sprintf("%g %s", e.Value, e.Unit), e.Measured, e.Released})
		}
	}
	return out
}

type Lens struct{ Key, Name, Question string }

var lenses = []Lens{
	{"infection", "Infection", "Could an infectious process account for the changes?"},
	{"cardiac", "Cardiovascular", "Could a cardiovascular change explain the rising pulse and pressure trend?"},
	{"breathing", "Respiratory", "Do the breathing changes track the oxygen readings and exam?"},
	{"medication", "Medication effects", "Does the symptom timeline line up with documented medication use?"},
	{"challenge", "Independent challenge", "Could timing, measurement quality or another explanation change the interpretation?"},
}

func lensFor(key string) (Lens, bool) {
	for _, l := range lenses {
		if key == l.Key {
			return l, true
		}
	}
	return Lens{}, false
}

type Claim struct {
	Text string
	IDs  []string
}
type Findings struct {
	Support, Counter []Claim
	Missing          string
}
type Review struct {
	Removed                  bool `json:",omitempty"`
	Corrected                bool `json:",omitempty"`
	Lens                     Lens
	Branch, Hash, Checkpoint string
	Findings                 Findings
	Sections                 []string
	Peer                     *Peer
	Error                    string
}
type Summary struct {
	Shared, Conflict Claim
	Unresolved       string
}
type Board struct {
	Corrected              bool `json:",omitempty"`
	WorkersRemoved         bool `json:",omitempty"`
	Reviews                []Review
	Summary                Summary
	Mode, Checkpoint, Hash string
	AI                     bool
}

func chartQuestion(text string) bool {
	for _, term := range []string{"investigat", "hypothes", "possible cause", "possible explanations", "what could explain", "what could be causing", "why is the patient", "why is this patient", "deteriorat", "differential", "five agents", "clinical review", "review the case", "review this case", "competing explanations", "why are they getting worse"} {
		if strings.Contains(text, term) {
			return true
		}
	}
	return false
}
