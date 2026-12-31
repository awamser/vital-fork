package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// startInvestigation returns once a model call is in flight. The model then
// waits for release and honors cancellation as the real gateway does.
func startInvestigation(t *testing.T, a *App, ctx context.Context) (release func(), done chan int) {
	t.Helper()
	model, gate, started := a.review, make(chan struct{}), make(chan struct{})
	var once sync.Once
	a.review = func(ctx context.Context, task ModelTask, dst any) error {
		once.Do(func() { close(started) })
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-gate:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return model(ctx, task, dst)
	}
	req := httptest.NewRequest("POST", "/api/replay", strings.NewReader(encode(Request{Case: ids[0], Cursor: 135, Preferred: "Investigate", Action: "Investigate"}))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	done = make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, req)
		done <- w.Code
	}()
	<-started
	return func() { close(gate) }, done
}

func TestDisconnectedInvestigationIsSaved(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.base = t.Context()
	ctx, leave := context.WithCancel(context.Background())
	release, done := startInvestigation(t, a, ctx)
	leave()
	// The viewer moves on while the run is still working.
	replay(t, a, &Request{Case: ids[0], Cursor: 300, Preferred: "Compare"})
	release()
	<-done
	history, err := a.db.history(getCase(a.cases, ids[0]).Snapshot)
	if err != nil || len(history) != 1 || history[0].Action != "Investigate" {
		t.Fatal("investigation lost after disconnect", history, err)
	}
	x := replay(t, a, &Request{Case: ids[0], Cursor: 135, Preferred: "Investigate", Run: history[0].ID})
	if strings.Count(x, `"Removed":true`) != 5 || strings.Contains(x, "reviews completed. Missing") {
		t.Fatal("incomplete saved run")
	}
	var p Pref
	if err := a.db.one(&p, "SELECT body AS data FROM preferences WHERE id=1"); err != nil || p.Cursor != 300 {
		t.Fatal("background run overwrote the newer position", p, err)
	}
}

func TestShutdownStopsInvestigation(t *testing.T) {
	a := testApp(t, t.TempDir())
	base, shutdown := context.WithCancel(context.Background())
	a.base = base
	_, done := startInvestigation(t, a, base)
	shutdown()
	if code := <-done; code == 200 {
		t.Fatal("run survived shutdown")
	}
	f := a.team.(Fly).Client.(*simulatedTeam)
	removed := 0
	f.deleted.Range(func(any, any) bool { removed++; return true })
	if removed == 0 {
		t.Fatal("workers not cleaned up")
	}
}
