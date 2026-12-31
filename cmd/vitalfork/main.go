package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := command(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func isolated(ctx context.Context) error {
	// This also covers a custom connector for a Pinecone data host.
	for attempt := 0; attempt < 3; attempt++ {
		out, err := exec.CommandContext(ctx, "sprite-env", "connectors", "list").Output()
		var grants struct{ Connections json.RawMessage }
		if err == nil && json.Unmarshal(out, &grants) == nil && grants.Connections != nil {
			var allowed []json.RawMessage
			if json.Unmarshal(grants.Connections, &allowed) != nil || len(allowed) != 0 {
				return fmt.Errorf("remove connector access from the template and workers")
			}
			return nil
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 400 * time.Millisecond):
			}
		}
	}
	return fmt.Errorf("cannot verify worker connector isolation")
}

func command(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("expected a command")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	switch args[0] {
	case "check-runtime":
		if !golden(scenario(0)) {
			return fmt.Errorf("synthetic replay check failed")
		}
		return nil
	case "check-isolation":
		return isolated(ctx)
	case "freeze":
		if len(args) != 2 {
			return fmt.Errorf("missing snapshot")
		}
		if err := isolated(ctx); err != nil {
			return err
		}
		return freeze(strings.NewReader(args[1]))
	case "worker":
		if len(args) != 4 || !roleBranch.MatchString(args[1]) || !cpPattern.MatchString(args[2]) {
			return fmt.Errorf("invalid worker arguments")
		}
		if err := isolated(ctx); err != nil {
			return err
		}
		return reviewWorker(liveDir, args[1], args[2], args[3])
	case "verify":
		return verifyCloud(ctx, &http.Client{CheckRedirect: noRedirect})
	case "setup":
		// Runs before the new version replaces the old one, so it must not
		// touch the database of the service that is still running.
		if _, err := discover(ctx, "openai"); err != nil {
			return err
		}
		var cases []Case
		for i := range ids {
			cases = append(cases, scenario(i))
		}
		return smokePine(ctx, cases)
	case "reset":
		return requestReset(liveDir + "/data")
	case "serve":
		if err := applyReset(liveDir + "/data"); err != nil {
			return fmt.Errorf("reset SQLite: %w", err)
		}
	default:
		return fmt.Errorf("unknown command")
	}
	d, err := openDB(liveDir + "/data")
	if err != nil {
		return fmt.Errorf("agent SQLite: %w", err)
	}
	defer d.Close()
	a, err := newApp(ctx, d)
	if err != nil {
		return err
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.base = parent
	s := http.Server{Addr: ":8080", Handler: a.handler(), BaseContext: func(net.Listener) context.Context { return parent }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 7 * time.Minute, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() { done <- s.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-parent.Done():
		clean, finish := context.WithTimeout(context.Background(), 4*time.Minute)
		defer finish()
		return s.Shutdown(clean)
	}
}

// Go through the running HTTP service so verification uses its lock and runtime.
func verifyCloud(ctx context.Context, client *http.Client) error {
	replay := func(q Request) (Run, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:8080/api/replay", strings.NewReader(encode(q)))
		if err != nil {
			return Run{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return Run{}, err
		}
		defer resp.Body.Close()
		var state struct{ Run Run }
		stage := "investigation"
		if q.Run != "" {
			stage = "saved replay"
		}
		if resp.StatusCode != 200 {
			detail, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
			return Run{}, fmt.Errorf("%s failed (HTTP %d): %q", stage, resp.StatusCode, strings.TrimSpace(string(detail)))
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&state) != nil || state.Run.ID == "" {
			return Run{}, fmt.Errorf("invalid %s response", stage)
		}
		return state.Run, nil
	}
	r, err := replay(Request{Case: ids[0], Cursor: 135, Action: "Investigate", Preferred: "Investigate"})
	if err != nil {
		return err
	}
	if r.Board == nil || len(r.Board.Reviews) != len(lenses) || !cpPattern.MatchString(r.Board.Checkpoint) || hash(r.Input) != r.Board.Hash {
		return fmt.Errorf("missing or invalid investigation provenance")
	}
	passed, removed, corrections := 0, 0, 0
	for i, rep := range r.Board.Reviews {
		if rep.Branch != "vital-fork-worker-"+r.ID+"-"+lenses[i].Key || rep.Checkpoint != r.Board.Checkpoint || rep.Hash != r.Board.Hash {
			return fmt.Errorf("invalid provenance")
		}
		if rep.Removed {
			removed++
		}
		if rep.Corrected {
			corrections++
		}
		if rep.Error == "" {
			passed++
			if rep.Removed {
				fmt.Println("Verified and removed", rep.Branch)
			}
		} else {
			fmt.Println(rep.Branch, rep.Error)
		}
	}
	if r.Board.Corrected {
		corrections++
	}
	peers := 0
	if r.Input.Chart != nil {
		peers = len(r.Input.Chart.Peers)
	}
	summary := r.Board.Summary.Shared.Text != ""
	fmt.Printf("Run %s · %d/5 verified reviews · %d/5 confirmed removals · %d draft retries · %d Pinecone matches · synthesis %t\n", r.ID, passed, removed, corrections, peers, summary)
	saved, err := replay(Request{Case: ids[0], Cursor: 135, Run: r.ID, Preferred: "Investigate"})
	if err != nil {
		return err
	}
	if encode(saved) != encode(r) {
		return fmt.Errorf("saved replay mismatch")
	}
	if passed != 5 || removed != 5 || !r.Board.WorkersRemoved || !summary || r.Warning != "" || peers != 5 {
		return fmt.Errorf("partial run %s saved and replayed. Check the unavailable stages and cleanup above", r.ID)
	}
	fmt.Println("Verified OpenAI synthesis, five Pinecone matches and replay", r.ID, r.Board.Checkpoint)
	return nil
}
func golden(c Case) bool {
	a := simulate(c.Events, 300, "", "A").Alert
	b := simulate(c.Events, 300, "", "B").Alert
	screen := simulate(c.Events, 300, "", "C").Alert
	return a != nil && b != nil && screen != nil && a.At == 240 && b.At == 135 && screen.At == 135
}
