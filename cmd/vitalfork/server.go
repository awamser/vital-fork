package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed dist/*
var assets embed.FS

// Only send fixed messages to the browser and verifier. Provider errors stay
// in service logs, where they can be associated with the failed operation.
type replayFailure struct {
	status  int
	message string
	cause   error
}

func (e *replayFailure) Error() string {
	if e.cause == nil {
		return e.message
	}
	return strings.TrimSuffix(e.message, ".") + ": " + e.cause.Error()
}
func (e *replayFailure) Unwrap() error { return e.cause }

var busyRun = &replayFailure{http.StatusConflict, "Another investigation is running.", nil}

type App struct {
	team                 TeamBackend
	teamMode             string
	review               Model
	db                   DB
	cases                []Case
	search               *Search
	model                *Gateway
	modelMode, storeMode string
	lock                 sync.Mutex
	base                 context.Context // Cancelled only when the service shuts down.
}

// Once started, an investigation spends money on workers and model calls. Keep it
// running if the browser disconnects so the result can still be saved.
func (a *App) detach(ctx context.Context) (context.Context, context.CancelFunc) {
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if a.base == nil {
		return run, cancel
	}
	stop := context.AfterFunc(a.base, cancel)
	return run, func() { stop(); cancel() }
}

func getCase(cases []Case, id string) Case {
	for _, c := range cases {
		if c.ID == id {
			return c
		}
	}
	return Case{}
}
func newApp(ctx context.Context, d DB) (*App, error) {
	cases, err := d.cases()
	if err != nil {
		return nil, err
	}
	team, err := cloudTeam()
	if err != nil {
		return nil, err
	}
	model, err := discover(ctx, "openai")
	if err != nil {
		return nil, err
	}
	pine, err := discover(ctx, "pinecone")
	if err != nil {
		return nil, err
	}
	if err = connectIndex(ctx, pine, false); err != nil {
		return nil, err
	}
	return &App{db: d, cases: cases, team: team, teamMode: liveMode, model: model, modelMode: "OpenAI", review: openAIReview(model, env("MODEL", "gpt-4.1-mini")), storeMode: "Pinecone", search: &Search{Store: Pinecone{G: pine}, Namespace: namespace(), Cases: cases}}, nil
}
func (a *App) state(ctx context.Context, q Request) (obj, error) {
	c := getCase(a.cases, q.Case)
	if c.ID == "" || q.Cursor < 0 || q.Cursor > 720 || !slices.Contains(actions, q.Preferred) {
		return nil, &replayFailure{400, "Invalid encounter, cursor or preferred action.", nil}
	}
	client := ctx
	rc := &requestContext{ctx, c, q.Cursor, a.search}
	var prior *Investigation
	if q.Previous != "" && q.Question != "" {
		var prev Run
		if a.db.one(&prev, "SELECT body AS data FROM runs WHERE id=? AND snapshot=?", q.Previous, c.Snapshot) == nil && prev.Input.Cutoff == q.Cursor {
			prior = prev.Investigation
		}
	}
	plan, notice := interpret(q, prior)
	if q.Question != "" {
		q.Action = plan.Action
		if notice == "" {
			q.Preferred = q.Action
		}
	}
	if q.Action == "Investigate" && (c.ID != ids[0] || c.Source != "Fixture") {
		notice = "Choose the index fixture for its expanded synthetic chart."
		q.Action = ""
	}
	if q.Run == "" && q.Action == "Investigate" {
		var cancel context.CancelFunc
		ctx, cancel = a.detach(ctx)
		defer cancel()
	}
	visible := prefix(c.Events, q.Cursor)
	matches := Matches{At: q.Cursor / 15 * 15, Hits: []Match{}, Message: "Choose “Which cases look similar?” to query Pinecone."}
	var searchTrace []Trace
	if q.Run == "" && (q.Action == "Similar" || q.Action == "Investigate") {
		started := time.Now()
		matches = a.search.find(ctx, c, q.Cursor, plan.matchCount())
		if q.Action == "Similar" {
			status := 200
			if len(matches.Hits) == 0 {
				status = 204
			}
			if strings.HasPrefix(matches.Message, "Retrieval unavailable") {
				status = 503
			}
			searchTrace = append(searchTrace, Trace{"Go", a.storeMode, "find_similar_cases", "", status, time.Since(started).Milliseconds()})
		}
	}
	state := obj{"Chart": chartAt(c, q.Cursor), "TeamMode": a.teamMode, "IDs": ids, "Labels": labels, "Case": c.ID, "Cursor": q.Cursor, "Source": c.Source, "Snapshot": c.Snapshot, "Events": visible, "Preferred": q.Preferred, "Agent": a.modelMode, "Search": a.storeMode, "Backend": "Fly agent", "Matches": matches, "Rules": []Result{simulate(visible, q.Cursor, "", "A"), simulate(visible, q.Cursor, "", "B"), simulate(visible, q.Cursor, "", "C")}, "Recognized": recognized(c, q.Cursor)}
	if notice != "" {
		state["Notice"] = notice
	}
	if q.Run != "" {
		var r Run
		if err := a.db.one(&r, "SELECT body AS data FROM runs WHERE id=? AND snapshot=?", q.Run, c.Snapshot); err != nil || r.Input.Cutoff != q.Cursor {
			return nil, &replayFailure{404, "Saved run unavailable at this cutoff.", nil}
		}
		state["Run"] = r
		if r.Board != nil && r.Input.Chart != nil {
			state["Chart"] = r.Input.Chart.Facts
		}
		if r.AgentMode != "" && r.Board == nil {
			state["Agent"] = r.AgentMode
		}
		if r.Warning != "" {
			state["Warning"] = r.Warning
		}
		if r.Retrieval != nil {
			state["Search"] = r.SearchMode
			state["Matches"] = r.Retrieval
		}
	} else {
		if q.Action == "Investigate" {
			if !a.lock.TryLock() {
				return nil, busyRun
			}
			defer a.lock.Unlock()
			r, err := runTeam(ctx, c, q.Cursor, matches, a.team, a.teamMode, a.storeMode, a.review)
			if err != nil {
				return nil, err
			}
			if err = a.db.save(r, "team-"+r.ID, q.Action); err != nil {
				return nil, err
			}
			state["Run"] = r
			state["Warning"] = r.Warning
		} else if q.Action != "" {
			if !slices.Contains(actions, q.Action) {
				return nil, &replayFailure{400, "Unsupported replay action.", nil}
			}
			if !a.lock.TryLock() {
				return nil, busyRun
			}
			defer a.lock.Unlock()
			beg := time.Now()
			r, key, err := a.db.comparison(rc, plan)
			if err != nil {
				return nil, err
			}
			cached := r.Trace != nil
			if cached {
				r.ID = runID()
				r.Citations = nil
			}
			r.Trace = []Trace{{"Go", r.Backend, requiredTool[q.Action], r.ID, 200, time.Since(beg).Milliseconds()}}
			if cached {
				r.Trace[0].Mode += " · cached"
			}
			r.Retrieval = nil
			r.SearchMode = a.storeMode
			r.AgentMode = a.modelMode
			r.Warning = ""
			if q.Action == "Similar" {
				r.Retrieval = &matches
				for _, tr := range searchTrace {
					tr.RunID = r.ID
					r.Trace = append(r.Trace, tr)
				}
			}
			r.Investigation = investigate(r, plan, matches)
			if a.model != nil {
				if err = reason(rc, &r, q.Action, a.model); err != nil {
					r.Warning = "OpenAI response unavailable or unverified. Showing computed evidence only."
					state["Warning"] = r.Warning
				}
			}
			if err = a.db.save(r, key, q.Action); err != nil {
				return nil, err
			}
			state["Run"] = r
		}
		// A viewer who left mid-run may have moved on. Keep their newer position.
		if client.Err() == nil {
			if err := a.db.prefer(Pref{c.ID, q.Preferred, q.Cursor}); err != nil {
				return nil, err
			}
		}
	}
	history, err := a.db.history(c.Snapshot)
	state["History"] = history
	return state, err
}
func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	files, _ := fs.Sub(assets, "dist")
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "vitalfork-ready") })
	mux.Handle("/", http.FileServer(http.FS(files)))
	mux.HandleFunc("/api/replay", func(w http.ResponseWriter, r *http.Request) {
		var q Request
		switch r.Method {
		case "GET":
			var p Pref
			if a.db.one(&p, "SELECT body AS data FROM preferences WHERE id=1") != nil {
				http.Error(w, "Unable to read preferences", 500)
				return
			}
			q = Request{Case: p.Case, Cursor: p.Cursor, Preferred: p.Preferred}
		case "POST":
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			dec.DisallowUnknownFields()
			if r.Header.Get("Content-Type") != "application/json" || dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF {
				http.Error(w, "Invalid request", 400)
				return
			}
		default:
			http.Error(w, "Invalid method", 405)
			return
		}
		state, err := a.state(r.Context(), q)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Replay request failed", err)
			var failure *replayFailure
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				http.Error(w, "Investigation timed out. Inspect worker cleanup before retrying.", 504)
			case errors.As(err, &failure):
				http.Error(w, failure.message, failure.status)
			default:
				http.Error(w, "Replay failed on the agent. Check the http service logs.", 500)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(state)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; object-src 'none'; frame-ancestors 'none'")
		if origin := r.Header.Get("Origin"); origin != "" && origin != "https://"+r.Host {
			http.Error(w, "Untrusted origin", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Forbidden", 403)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
