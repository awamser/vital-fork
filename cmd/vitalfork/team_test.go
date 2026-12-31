package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestFiveInvestigators(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	q := "What could explain this patient's deterioration? Investigate the most plausible causes independently."
	first := askAt(t, a, 135, q, "")
	r := first.Run
	if r == nil || r.Board == nil || r.Warning != "" || !r.Board.AI || len(r.Board.Reviews) != 5 || r.Board.Summary.Shared.Text == "" {
		t.Fatal("incomplete board", r)
	}
	if len(r.Input.Chart.Facts) != 14 || len(r.Input.Chart.Peers) != 5 || strings.Contains(encode(r), "room-c") {
		t.Fatal("unexpected chart or future data")
	}
	for i, x := range r.Board.Reviews {
		if x.Lens.Key != lenses[i].Key || x.Hash != r.Board.Hash || x.Error != "" {
			t.Fatal(x)
		}
		for _, list := range [][]Claim{x.Findings.Support, x.Findings.Counter} {
			for _, cl := range list {
				for _, id := range cl.IDs {
					if _, ok := r.Input.fact(id); !ok {
						t.Fatal(id)
					}
				}
			}
		}
	}
	second := askAt(t, a, 180, q, r.ID)
	if len(second.Run.Input.Chart.Facts) != 18 {
		t.Fatal("new evidence missing")
	}
	earlier := askAt(t, a, 130, q, second.Run.ID)
	if strings.Contains(encode(earlier), "room-b") || strings.Contains(encode(earlier), "med-review") {
		t.Fatal("rewind leak")
	}
	a.db.Close()
	reopened := testApp(t, dir)
	var saved reply
	if err := json.Unmarshal([]byte(replay(t, reopened, &Request{Case: ids[0], Preferred: "Investigate", Cursor: 135, Run: r.ID})), &saved); err != nil || encode(saved.Run) != encode(r) {
		t.Fatal("board changed after restart")
	}
	if res, err := reopened.state(context.Background(), Request{Case: ids[1], Preferred: "Investigate", Cursor: 135, Action: "Investigate"}); err != nil || res["Notice"] == nil || res["Run"] != nil {
		t.Fatal("unavailable record accepted")
	}
}
func TestChartBoundary(t *testing.T) {
	for _, bad := range []string{strings.Replace(string(supplement), "patient-f3a812", "patient-elsewhere", 1), strings.Replace(string(supplement), "encounter-f3a812", "encounter-elsewhere", 1), strings.Replace(string(supplement), `"intake"`, `"cough"`, 1)} {
		if _, err := parseChart([]byte(bad)); err == nil {
			t.Fatal("accepted invalid bundle")
		}
	}
	in := input(scenario(0), 135)
	in.Chart = packet(scenario(0), 135, Matches{})
	if !validInput(in) {
		t.Fatal("rejected fixture")
	}
	in.Chart.Facts = append(in.Chart.Facts, notes[len(notes)-1])
	if validInput(in) {
		t.Fatal("accepted hidden data")
	}
	if len(chartAt(Case{ID: ids[0], Source: "File"}, 720)) > 0 {
		t.Fatal("supplement incorrectly attached to import")
	}
}

type simulatedTeam struct {
	fakeSprites
	mu       sync.Mutex
	byName   map[string][]string
	denyRole string
}

func (f *simulatedTeam) Exec(ctx context.Context, name, stdin string, args ...string) ([]byte, error) {
	if name == templateName {
		return f.fakeSprites.Exec(ctx, name, stdin, args...)
	}
	var a Assignment
	if err := json.Unmarshal([]byte(stdin), &a); err != nil {
		return nil, err
	}
	if args[0] != "worker" || args[1] != name || !strings.HasSuffix(name, "-"+a.Role) {
		return nil, fmt.Errorf("bad route")
	}
	s, err := reviewStep(f.in, args[2], name, a)
	return raw(s), err
}
func validReviewDraft() Findings {
	return Findings{[]Claim{{"The cough preceded admission.", []string{"cough"}}}, []Claim{{"The onset remains uncertain.", []string{"intake"}}}, "An exact onset time is unavailable."}
}
func validSummaryDraft() Summary {
	r := validReviewDraft()
	return Summary{r.Support[0], r.Counter[0], r.Missing}
}
func TestTeamBrokerIsolation(t *testing.T) {
	for _, deny := range []string{"", "cardiac"} {
		a := testApp(t, t.TempDir())
		f := &simulatedTeam{byName: map[string][]string{}, denyRole: deny}
		fly := Fly{f, func(ctx context.Context, cp, name string) error {
			if cp != "v1" {
				return fmt.Errorf("inconsistent checkpoint")
			}
			if _, ok := f.created.LoadOrStore(name, true); ok {
				return fmt.Errorf("fork reused")
			}
			return nil
		}}
		a.team = fly
		a.review = f.model
		a.teamMode = "OpenAI · test double"
		r := askAt(t, a, 135, "Investigate competing hypotheses privateMarker", "").Run
		if r == nil || r.Board == nil || !r.Board.AI || r.Backend != "Fly Sprites" || r.Board.Summary.Shared.Text == "" || strings.Contains(encode(r), "Forged claim") {
			t.Fatal("bad team result", r)
		}
		if (deny != "") != (r.Warning != "") {
			t.Fatal(r.Warning)
		}
		for _, rep := range r.Board.Reviews {
			if (rep.Error != "") != (rep.Lens.Key == deny) {
				t.Fatal("failed review handling", rep)
			}
			if _, ok := f.deleted.Load(rep.Branch); !ok {
				t.Fatal("fork not cleaned up")
			}
			want := []string{"select", "investigate"}
			if rep.Lens.Key == deny {
				want = append(want, "investigate")
			}
			if !rep.Removed || !r.Board.WorkersRemoved || rep.Corrected != (rep.Lens.Key == deny) {
				t.Fatal("incorrect cleanup or retry status", rep)
			}
			if !slices.Equal(f.byName[rep.Lens.Key], want) {
				t.Fatal(f.byName)
			}
		}
		if !slices.Equal(f.byName["coordinator"], []string{"synthesize"}) {
			t.Fatal("coordinator did not run")
		}
	}
}
func TestModelBoundary(t *testing.T) {
	a := testApp(t, t.TempDir())
	g := &Gateway{provider: "openai", routes: map[string]string{"responses": "http://sprite.internal/test/responses"}}
	var calls atomic.Int32
	g.client = fakeHTTP(func(req *http.Request) (int, string) {
		calls.Add(1)
		data, _ := io.ReadAll(req.Body)
		text := string(data)
		for _, s := range []string{`"store":false`, `"strict":true`, `"type":"json_schema"`} {
			if !strings.Contains(text, s) {
				t.Error(s)
			}
		}
		if req.Header.Get("Authorization") != "" || strings.Contains(text, "privateMarker") || strings.Contains(text, "med-review") {
			t.Error("unexpected disclosure")
		}
		var value any = validReviewDraft()
		if strings.Contains(text, "review_select") {
			value = Selection{Sections: []string{"Vitals", "History"}}
		}
		if strings.Contains(text, "review_synthesize") {
			value = validSummaryDraft()
		}
		return 200, encode(obj{"status": "completed", "output": []obj{{"type": "message", "content": []obj{{"type": "output_text", "text": encode(value)}}}}})
	})
	a.review = openAIReview(g, "test")
	a.teamMode = "test OpenAI"
	res := askAt(t, a, 135, "Investigate possible causes privateMarker", "")
	if res.Run.Warning != "" || calls.Load() != 11 {
		t.Fatal(res.Run.Warning, calls.Load())
	}

}
func TestUnverifiedReview(t *testing.T) {
	c := scenario(0)
	in := input(c, 135)
	in.Chart = packet(c, 135, Matches{})
	bad := validReviewDraft()
	branch := "vital-fork-worker-000000000000-infection"
	for _, invalid := range []Claim{{"Absent", []string{"inhaler"}}, {"Future", []string{"film"}}, {"Start therapy", []string{"cough"}}, {"Unsupported count 500", []string{"cough"}}, {"No citation", nil}} {
		bad.Support = []Claim{invalid}
		if _, err := reviewStep(in, "v1", branch, Assignment{"infection", &Selection{Sections: []string{"History"}}, &bad}); err == nil {
			t.Error(invalid)
		}
	}
	a := testApp(t, t.TempDir())
	a.review = func(context.Context, ModelTask, any) error { return fmt.Errorf("denied") }
	a.teamMode = "OpenAI · unavailable"
	r := askAt(t, a, 135, "Investigate hypotheses", "").Run
	if r.Warning == "" || r.Board.Summary.Shared.Text != "" {
		t.Fatal("failed provider silently replaced")
	}
	for _, rep := range r.Board.Reviews {
		if rep.Error == "" || rep.Findings.Support != nil {
			t.Error(rep)
		}
	}
}

func (f *simulatedTeam) model(_ context.Context, task ModelTask, dst any) error {
	b, err := f.draft(task)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
func (f *simulatedTeam) draft(task ModelTask) ([]byte, error) {
	f.mu.Lock()
	f.byName[task.Role] = append(f.byName[task.Role], task.Stage)
	f.mu.Unlock()
	if f.in.Cutoff == 135 && (strings.Contains(string(task.Context), "film") || strings.Contains(string(task.Context), "med-review")) {
		return nil, fmt.Errorf("future leak")
	}
	if task.Stage != "synthesize" && strings.Contains(string(task.Context), "reviews") {
		return nil, fmt.Errorf("sibling leaked")
	}
	switch task.Stage {
	case "select":
		return raw(Selection{Sections: []string{"Vitals", "History"}, PeerID: ""}), nil
	case "investigate":
		if strings.Contains(string(task.Context), "inhaler") {
			return nil, fmt.Errorf("unrequested section")
		}
		if task.Role == f.denyRole {
			return raw(Findings{Support: []Claim{{"Forged claim", []string{"film"}}}, Missing: "Unknown."}), nil
		}
		return raw(validReviewDraft()), nil
	case "synthesize":
		if strings.Contains(string(task.Context), "Forged claim") {
			return nil, fmt.Errorf("unverified input")
		}
		return raw(validSummaryDraft()), nil
	}
	return nil, fmt.Errorf("unexpected stage")
}

func TestRecoverRejectedDraftsOnSameWorkers(t *testing.T) {
	a := testApp(t, t.TempDir())
	base := a.review
	fly := a.team.(Fly)
	var forks, calls, corrections atomic.Int32
	fly.Fork = func(context.Context, string, string) error {
		forks.Add(1)
		return nil
	}
	a.team = fly
	affected := []string{"cardiac", "infection", "medication"}
	a.review = func(ctx context.Context, task ModelTask, dst any) error {
		calls.Add(1)
		if err := base(ctx, task, dst); err != nil {
			return err
		}
		if task.Correction != "" {
			corrections.Add(1)
			prompt, _, err := modelSpec(task)
			want := "claim wording rejected"
			if task.Stage == "synthesize" {
				want = "Shared: " + want
			}
			if err != nil || task.Correction != want || !strings.Contains(prompt, task.Correction) || strings.Contains(encode(task), "REJECTED") {
				t.Error("invalid correction", task.Role)
			}
		} else if task.Stage == "investigate" && slices.Contains(affected, task.Role) {
			dst.(*Findings).Support[0].Text = "REJECTED 123"
		} else if task.Stage == "synthesize" {
			dst.(*Summary).Shared.Text = "REJECTED 123"
		}
		return nil
	}
	r := askAt(t, a, 135, "Investigate possible causes", "").Run
	if r == nil || r.Board == nil || r.Warning != "" || strings.Contains(encode(r), "REJECTED") || !r.Board.WorkersRemoved || !r.Board.Corrected {
		t.Fatal("expected a complete, validated run with cleanup")
	}
	if forks.Load() != 5 || corrections.Load() != 4 || calls.Load() != 15 {
		t.Fatal(forks.Load(), corrections.Load(), calls.Load())
	}
	for _, rep := range r.Board.Reviews {
		if !rep.Removed || rep.Corrected != slices.Contains(affected, rep.Lens.Key) {
			t.Error("wrong activity", rep.Lens.Key)
		}
	}
}

func TestClaimCitationSchema(t *testing.T) {
	facts := []Fact{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}}
	for _, tc := range []struct {
		stage, role, key string
		fields           []string
	}{
		{"investigate", "infection", "read_sections", []string{"Support", "Counter"}},
		{"synthesize", "coordinator", "sources", []string{"Shared", "Conflict"}},
	} {
		for _, n := range []int{0, 1, 5} {
			task := ModelTask{Stage: tc.stage, Role: tc.role, Context: raw(obj{tc.key: facts[:n]})}
			_, schema, err := modelSpec(task)
			if n == 0 {
				if err == nil {
					t.Error("unconstrained citation request", tc.stage)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range tc.fields {
				claim := schema["properties"].(obj)[field].(obj)
				if tc.stage == "investigate" {
					claim = claim["items"].(obj)
				}
				ids := claim["properties"].(obj)["IDs"].(obj)
				enum := ids["items"].(obj)["enum"].([]string)
				if ids["minItems"] != 1 || ids["maxItems"] != min(n, 4) || !slices.Equal(enum, []string{"a", "b", "c", "d", "e"}[:n]) {
					t.Error(field, ids)
				}
			}
		}
	}
}

func TestSynthesisCitationFailures(t *testing.T) {
	for _, tc := range []struct {
		field   string
		ids     []string
		reason  string
		recover bool
	}{
		{"Shared", nil, "missing citations", true},
		{"Conflict", nil, "missing citations", false},
		{"Shared", []string{"a", "b", "c", "d", "e", "f", "g"}, "too many citations", false},
		{"Conflict", []string{"cough", "cough"}, "unknown or duplicate citation", false},
		{"Shared", []string{"film"}, "unknown or duplicate citation", false},
	} {
		t.Run(tc.field+" "+tc.reason, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			base := a.review
			attempts := 0
			a.review = func(ctx context.Context, task ModelTask, dst any) error {
				if err := base(ctx, task, dst); err != nil {
					return err
				}
				if task.Stage != "synthesize" {
					return nil
				}
				attempts++
				if attempts == 2 {
					if task.Correction != tc.field+": "+tc.reason {
						t.Error("wrong correction", task.Correction)
					}
					if tc.recover {
						return nil
					}
				}
				s := dst.(*Summary)
				if tc.field == "Shared" {
					s.Shared.IDs = tc.ids
				} else {
					s.Conflict.IDs = tc.ids
				}
				return nil
			}
			r := askAt(t, a, 135, "Investigate possible causes", "").Run
			if attempts != 2 || !r.Board.Corrected || !r.Board.WorkersRemoved || len(r.Board.Reviews) != 5 {
				t.Fatal("unexpected retry or worker state", attempts)
			}
			for _, rep := range r.Board.Reviews {
				if rep.Error != "" || rep.Corrected {
					t.Error("review affected", rep.Lens.Key)
				}
			}
			if tc.recover {
				if r.Warning != "" || encode(r.Board.Summary) != encode(validSummaryDraft()) {
					t.Fatal("correction failed", r.Warning)
				}
			} else if !strings.Contains(r.Warning, "No verified synthesis") || encode(r.Board.Summary) != encode(Summary{}) {
				t.Fatal("unverified synthesis accepted")
			}
		})
	}
}

func (in Input) fact(id string) (Fact, bool) {
	for _, f := range readings(in) {
		if f.ID == id {
			return f, true
		}
	}
	return Fact{}, false
}
