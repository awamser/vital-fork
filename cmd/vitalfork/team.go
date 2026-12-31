package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The model selects chart tools independently for each fork. Only this
// role's tool results appear in its second request. Peer differences are
// contextual comparisons, never evidence about the index patient.
var errCleanup = errors.New("worker cleanup unconfirmed")

type Selection struct {
	Sections []string
	PeerID   string
}
type Assignment struct {
	Role     string
	Select   *Selection
	Findings *Findings
}
type ModelTask struct {
	Stage, Role string
	Context     json.RawMessage
	Correction  string `json:",omitempty"`
}
type Step struct {
	Task   *ModelTask
	Report *Review
}
type Model func(context.Context, ModelTask, any) error
type Exchange func(context.Context, Assignment) (Step, error)
type TeamBackend interface {
	Name() string
	Prepare(context.Context, Input, string) (string, error)
	Session(context.Context, string, string, func(Exchange) error) error
}

func raw(v any) json.RawMessage { return json.RawMessage(encode(v)) }
func sections(in Input) []string {
	var names []string
	for _, f := range readings(in) {
		if !slices.Contains(names, f.Section) {
			names = append(names, f.Section)
		}
	}
	return names
}

func reviewStep(in Input, cp, branch string, a Assignment) (Step, error) {
	l, ok := lensFor(a.Role)
	if !ok || in.Chart == nil || !strings.HasSuffix(branch, "-"+l.Key) {
		return Step{}, fmt.Errorf("invalid role")
	}
	rep := Review{Lens: l, Branch: branch, Hash: hash(in), Checkpoint: cp}
	available := sections(in)
	prompt := obj{"question": l.Question, "cutoff_minutes_from_admission": in.Cutoff}
	if a.Select == nil {
		prompt["available_sections"] = available
		prompt["available_trajectories"] = in.Chart.Peers
		prompt["visible_vitals"] = append(slices.Clone(in.Admission), in.Suffix...)
		return Step{Task: &ModelTask{Stage: "select", Role: l.Key, Context: raw(prompt)}}, nil
	}
	sel := a.Select
	if len(sel.Sections) < 1 || len(sel.Sections) > len(available) {
		return Step{}, fmt.Errorf("invalid sections")
	}
	for _, s := range sel.Sections {
		if !slices.Contains(available, s) || slices.Contains(rep.Sections, s) {
			return Step{}, fmt.Errorf("unknown section")
		}
		rep.Sections = append(rep.Sections, s)
	}
	if !slices.Contains(rep.Sections, "Vitals") {
		rep.Sections = append(rep.Sections, "Vitals")
	}
	if sel.PeerID != "" {
		for _, x := range in.Chart.Peers {
			if x.ID == sel.PeerID {
				rep.Peer = &x
			}
		}
		if rep.Peer == nil {
			return Step{}, fmt.Errorf("unknown peer")
		}
	}
	allowed := map[string]bool{}
	var facts []Fact
	for _, f := range readings(in) {
		if slices.Contains(rep.Sections, f.Section) {
			allowed[f.ID] = true
			facts = append(facts, f)
		}
	}
	if a.Findings == nil {
		prompt["read_sections"] = facts
		prompt["compare_trajectory"] = rep.Peer
		return Step{Task: &ModelTask{Stage: "investigate", Role: l.Key, Context: raw(prompt)}}, nil
	}
	rep.Findings = *a.Findings
	if err := checkFindings(rep.Findings, allowed); err != nil {
		return Step{}, err
	}
	return Step{Report: &rep}, nil
}

var blockedDraft = regexp.MustCompile(`(?i)([0-9]|https?:|[<>]|\b(prescrib\w*|diagnos\w*|confirmed|definitive\w*|proven|ruled out|treat\w*|administer\w*|recommend\w*|should|must|give|start|stop|order|increase the dose|intervention|mg|antibiotic\w*|discharge|therapy|therapies)\b)`)

func draft(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 480 && !blockedDraft.MatchString(s)
}

const maxClaimCitations = 4

func checkClaim(c Claim, allowed map[string]bool) error {
	if !draft(c.Text) {
		return errors.New("claim wording rejected")
	}
	if len(c.IDs) == 0 {
		return errors.New("missing citations")
	}
	if len(c.IDs) > maxClaimCitations {
		return errors.New("too many citations")
	}
	for i, id := range c.IDs {
		if !allowed[id] || slices.Contains(c.IDs[:i], id) {
			return errors.New("unknown or duplicate citation")
		}
	}
	return nil
}
func checkFindings(f Findings, allowed map[string]bool) error {
	if !draft(f.Missing) {
		return errors.New("uncertainty wording rejected")
	}
	if len(f.Support)+len(f.Counter) == 0 || len(f.Support) > 3 || len(f.Counter) > 3 {
		return errors.New("invalid observation count")
	}
	for _, list := range [][]Claim{f.Support, f.Counter} {
		for _, claim := range list {
			if err := checkClaim(claim, allowed); err != nil {
				return err
			}
		}
	}
	return nil
}

// Each reviewer and the coordinator have one correction budget. Only retry
// content validation. Transport failures and access denials are not drafts.
// Validation errors contain only fixed labels, never rejected model text.
func checkedDraft(ctx context.Context, model Model, runID string, task ModelTask, corrected *bool, fresh func() any, validate func() error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := model(ctx, task, fresh()); err != nil {
			return fmt.Errorf("OpenAI %s: %w", task.Stage, err)
		}
		err := validate()
		if err == nil {
			return nil
		}
		if *corrected {
			return fmt.Errorf("OpenAI %s validation: %w", task.Stage, err)
		}
		*corrected = true
		task.Correction = err.Error()
		fmt.Fprintln(os.Stderr, "Draft correction", runID, task.Role, task.Stage, task.Correction)
	}
}

func singleReview(ctx context.Context, in Input, backend TeamBackend, cp, id string, l Lens, model Model) (Review, error) {
	branch := "vital-fork-worker-" + id + "-" + l.Key
	a := Assignment{Role: l.Key}
	base := Review{Lens: l, Branch: branch, Hash: hash(in), Checkpoint: cp}
	var result Review
	phase := "fork creation"
	entered, corrected := false, false
	err := backend.Session(ctx, cp, branch, func(exchange Exchange) error {
		entered = true
		// A malformed draft must never become a failing remote command. Check
		// the assignment here, then independently verify the real Sprite's reply.
		expected, err := reviewStep(in, cp, branch, a)
		if err != nil {
			return err
		}
		for _, stage := range []string{"worker startup", "chart selection", "report verification"} {
			phase = stage
			s, err := exchange(ctx, a)
			if err != nil {
				return fmt.Errorf("%s: %w", stage, err)
			}
			if encode(s) != encode(expected) {
				return fmt.Errorf("%s: mismatched worker result", stage)
			}
			if s.Report != nil {
				result = *s.Report
				return nil
			}
			var fresh func() any
			switch s.Task.Stage {
			case "select":
				phase = "OpenAI chart selection"
				fresh = func() any { a.Select = &Selection{}; return a.Select }
			case "investigate":
				phase = "OpenAI evidence review"
				fresh = func() any { a.Findings = &Findings{}; return a.Findings }
			default:
				return fmt.Errorf("unknown phase")
			}
			err = checkedDraft(ctx, model, id, *s.Task, &corrected, fresh, func() error {
				var validation error
				expected, validation = reviewStep(in, cp, branch, a)
				return validation
			})
			if err != nil {
				return err
			}
		}
		return fmt.Errorf("exhausted review budget")
	})
	// Session enters work only after a confirmed fork and defers deletion.
	removed := entered && !errors.Is(err, errCleanup)
	if err != nil || result.Branch == "" {
		base.Removed = removed
		base.Corrected = corrected
		base.Error = "Review unavailable during " + phase + ". This review is excluded from synthesis."
		if errors.Is(err, errCleanup) {
			base.Error = "Worker cleanup was not confirmed. Check this branch in Fly before retrying."
		}
		if err == nil {
			err = errors.New("missing worker report")
		}
		return base, err
	}
	result.Removed = removed
	result.Corrected = corrected
	return result, nil
}
func synthesize(ctx context.Context, id string, in Input, board *Board, model Model) error {
	allowed := map[string]bool{}
	reports := map[string]Findings{}
	for _, r := range board.Reviews {
		if r.Error != "" {
			continue
		}
		reports[r.Lens.Key] = r.Findings
		for _, list := range [][]Claim{r.Findings.Support, r.Findings.Counter} {
			for _, cl := range list {
				for _, id := range cl.IDs {
					allowed[id] = true
				}
			}
		}
	}
	if len(reports) < 2 {
		return fmt.Errorf("insufficient reviews")
	}
	var cited []Fact
	for _, f := range readings(in) {
		if allowed[f.ID] {
			cited = append(cited, f)
		}
	}
	task := ModelTask{Stage: "synthesize", Role: "coordinator", Context: raw(obj{"reviews": reports, "sources": cited})}
	var s Summary
	err := checkedDraft(ctx, model, id, task, &board.Corrected, func() any { s = Summary{}; return &s }, func() error {
		if err := checkClaim(s.Shared, allowed); err != nil {
			return fmt.Errorf("Shared: %w", err)
		}
		if err := checkClaim(s.Conflict, allowed); err != nil {
			return fmt.Errorf("Conflict: %w", err)
		}
		if !draft(s.Unresolved) {
			return errors.New("uncertainty wording rejected")
		}
		return nil
	})
	if err != nil {
		return err
	}
	board.Summary = s
	return nil
}
func runTeam(ctx context.Context, c Case, t int, m Matches, backend TeamBackend, mode, search string, model Model) (Run, error) {
	if model == nil || backend == nil {
		return Run{}, fmt.Errorf("investigation services unavailable")
	}
	if c.ID != ids[0] || c.Source != "Fixture" {
		return Run{}, fmt.Errorf("select the index fixture")
	}
	ctx, cancel := context.WithTimeout(ctx, 270*time.Second)
	defer cancel()
	r := Run{ID: runID(), Backend: backend.Name(), Input: input(c, t), Snapshot: c.Snapshot, Source: c.Source, Mapping: provenance(c, t), Retrieval: &m, SearchMode: search, AgentMode: mode}
	r.Input.Chart = packet(c, t, m)
	cp, err := backend.Prepare(ctx, r.Input, r.ID)
	if err != nil {
		return Run{}, err
	}
	b := &Board{Mode: mode, AI: true, Hash: hash(r.Input), Checkpoint: cp, Reviews: make([]Review, len(lenses))}
	r.Board = b
	var wg sync.WaitGroup
	traces := make([]Trace, len(lenses))
	// Concurrency is bounded by the five fixed roles. Every branch gets
	// its own context, input copy and tool dialogue.
	for i, l := range lenses {
		wg.Go(func() {
			started := time.Now()
			var copyIn Input
			if err := json.Unmarshal(raw(r.Input), &copyIn); err != nil {
				panic(err)
			}
			report, e := singleReview(ctx, copyIn, backend, cp, r.ID, l, model)
			b.Reviews[i] = report
			status := 200
			if e != nil {
				fmt.Fprintln(os.Stderr, "Review unavailable", report.Branch, e)
				status = 502
			}
			traces[i] = Trace{mode, backend.Name(), "review_" + l.Key, r.ID, status, time.Since(started).Milliseconds()}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return Run{}, ctx.Err()
	}
	r.Trace = traces
	passed := 0
	b.WorkersRemoved = true
	for _, rep := range b.Reviews {
		b.WorkersRemoved = b.WorkersRemoved && rep.Removed
		if rep.Error == "" {
			passed++
		}
	}

	if passed < 5 {
		r.Warning = fmt.Sprintf("%d of 5 reviews completed. Missing reviews are excluded. Check the worker and model connections.", passed)
	}
	for _, rep := range b.Reviews {
		if strings.Contains(rep.Error, "cleanup") {
			r.Warning += " Check Fly for " + rep.Branch + "."
		}
	}
	started := time.Now()
	status := 200
	if err := synthesize(ctx, r.ID, r.Input, b, model); err != nil {
		fmt.Fprintln(os.Stderr, "Synthesis unavailable", r.ID, err)
		status = 502
		r.Warning = strings.TrimSpace(r.Warning + " No verified synthesis is available.")
	}
	r.Trace = append(r.Trace, Trace{mode, "Coordinator", "synthesize", r.ID, status, time.Since(started).Milliseconds()})
	summary := b.Summary.Shared.Text
	if summary == "" {
		summary = r.Warning
	}
	if summary == "" {
		summary = "The available record is too limited to compare explanations."
	}
	r.Investigation = &Investigation{Plan: Plan{Action: "Investigate", Count: 5}, Title: "What could explain this patient’s deterioration?", Text: summary}
	return r, nil
}
