package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestHostedWalkthrough(t *testing.T) {
	a := testApp(t, t.TempDir())
	var frozen Input
	var checkpoint string
	var mu sync.Mutex
	created, removed := map[string]bool{}, map[string]bool{}
	calls := 0
	api := &spritesAPI{token: "fixture-token"}
	api.client = fakeHTTP(func(r *http.Request) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if r.URL.Host != "api.sprites.dev" || r.Header.Get("Sprites-Api-Version") != "2026-12-01" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("missing scoped Fly request")
			return 403, ""
		}
		parts := strings.Split(r.URL.Path, "/")
		name := parts[3]
		if r.Method == "DELETE" {
			if !created[name] || removed[name] {
				t.Error("unexpected deletion", name)
			}
			removed[name] = true
			return 204, ""
		}
		if r.Method == "GET" && r.URL.Path == "/v1/sprites/"+templateName+"/checkpoints" {
			return 200, encode([]obj{{"id": "v9", "comment": "different run"}, {"id": checkpoint, "comment": nil}})
		}
		var body struct {
			Argv    []string
			ID, Dir string
			Name    string `json:"new_sprite_name"`
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "fixture-token") || json.Unmarshal(raw, &body) != nil {
			t.Error("invalid body")
			return 400, ""
		}
		switch parts[4] {
		case "exec":
			if body.Argv[0] != workerPath || body.Dir != liveDir {
				t.Error("wrong path")
			}
			args := body.Argv[1:]
			out := ""
			if name == templateName {
				if args[0] != "freeze" || json.Unmarshal([]byte(args[1]), &frozen) != nil || !validInput(frozen) {
					t.Error("bad snapshot")
				}
			} else {
				var assignment Assignment
				if !created[name] || removed[name] || args[0] != "worker" || args[1] != name || args[2] != checkpoint || json.Unmarshal([]byte(args[3]), &assignment) != nil {
					t.Error("misrouted worker")
					return 400, ""
				}
				s, err := reviewStep(frozen, checkpoint, name, assignment)
				if err != nil {
					t.Error(err)
				}
				out = encode(s)
			}
			return 200, "{\"type\":\"exec_status\"}\n" + encode(obj{"type": "exec", "exit_status": 0, "stdout": out})
		case "checkpoint":
			if frozen.Chart == nil || checkpoint != "" || name != templateName {
				t.Error("checkpoint ordering")
			}
			checkpoint = body.ID
			return 200, encode(obj{"type": "checkpoint", "id": checkpoint})
		case "fork":
			if name != templateName || created[body.Name] || body.ID != checkpoint || !roleBranch.MatchString(body.Name) {
				t.Error("fork mismatch")
			}
			created[body.Name] = true
			return 200, encode(obj{"type": "fork", "sprite": obj{"name": body.Name}})
		}
		return 404, ""
	})
	a.team = Fly{api, api.fork}
	a.teamMode = liveMode
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		return w.Result(), nil
	})}
	if err := verifyCloud(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	if calls != 28 || len(removed) != 5 || len(created) != 5 {
		t.Fatal("expected one freeze, two checkpoint operations, five forks, fifteen exchanges and five deletions", calls)
	}
}
func TestCheckpointIdentity(t *testing.T) {
	const run = "vitalfork-0123456789ab"
	for _, tc := range []struct {
		label, response, want string
		reject                bool
	}{
		{"named", `[{"id":"vitalfork-0123456789ab"}]`, run, false},
		{"named and tagged", `[{"id":"vitalfork-0123456789ab","comment":"vitalfork-0123456789ab"}]`, run, false},
		{"assigned version", `{"checkpoints":[{"id":"v5"},{"id":"v4","comment":"vitalfork-0123456789ab"}]}`, "v4", false},
		{"no unrelated fallback", `[{"id":"v33","comment":"different"}]`, "", false},
		{"conflict", `[{"id":"vitalfork-0123456789ab","comment":"different"}]`, "", true},
		{"automatic", `[{"id":"v3","comment":"vitalfork-0123456789ab","is_auto":true}]`, "", true},
		{"duplicate", `[{"id":"v3","comment":"vitalfork-0123456789ab"},{"id":"v4","comment":"vitalfork-0123456789ab"}]`, "", true},
		{"bad id", `[{"id":"../../other","comment":"vitalfork-0123456789ab"}]`, "", true},
		{"bad response", `{"type":"error"}`, "", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			list, err := readCheckpoints(strings.NewReader(tc.response))
			var got string
			if err == nil {
				got, err = matchCheckpoint(list.Checkpoints, run)
			}
			if got != tc.want || (err != nil) != tc.reject {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestCheckpointFailureReportedBeforeFork(t *testing.T) {
	a := testApp(t, t.TempDir())
	api := &spritesAPI{"test", fakeHTTP(func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case "/v1/sprites/" + templateName + "/exec":
			return 200, `{"type":"exec","exit_status":0}`
		case "/v1/sprites/" + templateName + "/checkpoint":
			return 403, `{"error":"secret"}`
		}
		t.Fatal("unexpected call after denied checkpoint", r.URL.Path)
		return 500, ""
	})}
	a.team = Fly{api, api.fork}
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		return w.Result(), nil
	})}
	err := verifyCloud(t.Context(), client)
	if err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "Template checkpoint failed") || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}
func TestCloudFailures(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		fork, exec string
		del        int
		cleanup    bool
	}{
		{`{"type":"error"}`, "", 0, false},
		{`{"type":"fork","sprite":{"name":"unrelated"}}`, "", 0, false},
		{"", `{"type":"exec","exit_status":1}`, 204, false},
		{"", `{"type":"exec_status"}`, 204, false},
		{"", `{"type":"exec","exit_status":0,"truncated":true}`, 403, true},
	} {
		name := "vital-fork-worker-0123456789ab-cardiac"
		deleted := false
		api := &spritesAPI{"fake", fakeHTTP(func(r *http.Request) (int, string) {
			if r.Method == "DELETE" {
				deleted = true
				return tc.del, ""
			}
			if strings.HasSuffix(r.URL.Path, "/fork") {
				if tc.fork != "" {
					return 200, tc.fork
				}
				return 200, encode(obj{"type": "fork", "sprite": obj{"name": name}})
			}
			return 200, tc.exec
		})}
		f := Fly{api, api.fork}
		err := f.Session(ctx, "v1", name, func(send Exchange) error { _, err := send(ctx, Assignment{Role: "cardiac"}); return err })
		if err == nil || errors.Is(err, errCleanup) != tc.cleanup || deleted != (tc.del != 0) {
			t.Fatal("failure not handled", tc, err)
		}
		if api.Destroy(ctx, templateName) == nil {
			t.Error("parent deletion permitted")
		}
	}
}
func TestIndexSetup(t *testing.T) {
	t.Setenv("VITALFORK_PINECONE_INDEX", "demo")
	for _, tc := range []struct {
		status      int
		setup, pass bool
		writes      int
	}{{404, true, true, 1}, {404, false, false, 0}, {403, true, false, 0}, {200, true, true, 0}, {200, false, true, 0}} {
		g, err := parseGateway([]byte(`{"match":"connected","connector":{"provider":"pinecone","upstream_host":"api.pinecone.io","gateway_base_url":"http://sprite.internal/v1/gateway/pinecone/test","usage_snippet":"/indexes /indexes/{index}/query /indexes/{index}/vectors/upsert"}}`), "pinecone", "")
		if err != nil {
			t.Fatal(err)
		}
		writes := 0
		g.client = fakeHTTP(func(r *http.Request) (int, string) {
			if r.Method == "POST" {
				writes++
				b, _ := io.ReadAll(r.Body)
				for _, param := range []string{`"dimension":15`, `"metric":"euclidean"`, `"name":"demo"`} {
					if !strings.Contains(string(b), param) {
						t.Error("invalid index", param)
					}
				}
				return 201, "{}"
			}
			if writes == 0 && tc.status != 200 {
				return tc.status, "{}"
			}
			return 200, `{"name":"demo","dimension":15,"metric":"euclidean","vector_type":"dense","status":{"ready":true}}`
		})
		if err := connectIndex(t.Context(), g, tc.setup); (err == nil) != tc.pass || writes != tc.writes {
			t.Fatal(tc, err, writes)
		}
	}
}
func TestOriginPolicy(t *testing.T) {
	a := testApp(t, t.TempDir())
	for origin, code := range map[string]int{"https://demo.sprites.app": 200, "https://example.invalid": 403, "http://demo.sprites.app": 403} {
		req := httptest.NewRequest("GET", "https://demo.sprites.app/api/replay", nil)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, req)
		if w.Code != code {
			t.Error(origin, w.Code)
		}
	}
}

func TestAgentConnectorSelection(t *testing.T) {
	for _, account := range []string{"", "provider-name", "provider-id"} {
		d := obj{"match": "connected", "connector": obj{"provider": "openai", "provider_account_id": "provider-id", "provider_account_name": "provider-name", "gateway_base_url": "http://sprite.internal/v1/gateway/openai/connector", "usage_snippet": "$gateway/v1/responses"}, "candidates": []obj{{"provider": "pinecone"}}}
		if _, err := parseGateway(raw(d), "openai", account); err != nil {
			t.Error(err)
		}
		if _, err := parseGateway(raw(d), "openai", "wrong"); err == nil {
			t.Error("mismatch")
		}
		delete(d["connector"].(obj), "provider_account_name")
		delete(d["connector"].(obj), "provider_account_id")
		if _, err := parseGateway(raw(d), "openai", ""); err != nil {
			t.Error(err)
		}
	}
}

func TestWorkerExitDiagnostics(t *testing.T) {
	const branch = "vital-fork-worker-0123456789ab-cardiac"
	for _, tc := range []struct {
		event obj
		want  string
	}{
		{obj{"type": "exec", "exit_status": 1, "stderr": "cannot verify worker connector isolation\n"}, "cannot verify worker connector isolation on " + branch + " (exit 1)"},
		{obj{"type": "exec", "exit_status": 2, "stderr": "invalid role\nSECRET"}, "worker command failed on " + branch + " (exit 2)"},
		{obj{"type": "exec", "exit_status": 0, "truncated": true}, "truncated Fly command output on " + branch},
		{obj{"type": "exec_status"}, "missing Fly command completion on " + branch},
	} {
		api := &spritesAPI{"fake", fakeHTTP(func(*http.Request) (int, string) { return 200, encode(tc.event) })}
		_, err := api.Exec(t.Context(), branch, "{}", "worker")
		if err == nil || err.Error() != tc.want {
			t.Errorf("got %v, want %s", err, tc.want)
		}
	}
}

func TestWorkerIsolationDuringStartup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CHECK_LOG", filepath.Join(dir, "checks"))
	const helper = `#!/bin/sh
if [ ! -f "$CHECK_LOG" ]; then
	echo first > "$CHECK_LOG"
	exit 1
fi
echo next >> "$CHECK_LOG"
echo "$GRANTS"
`
	if err := os.WriteFile(filepath.Join(dir, "sprite-env"), []byte(helper), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRANTS", `{"connections":[]}`)
	if err := isolated(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GRANTS", `{"connections":[{"provider":"openai"}]}`)
	if err := isolated(t.Context()); err == nil || !strings.Contains(err.Error(), "remove connector access") {
		t.Fatal(err)
	}
	log, err := os.ReadFile(os.Getenv("CHECK_LOG"))
	if err != nil || string(log) != "first\nnext\nnext\n" {
		t.Fatalf("expected one startup retry and immediate grant rejection, got %q (%v)", log, err)
	}
}
