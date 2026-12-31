package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(t *testing.T, dir string) *App {
	t.Helper()
	d, err := openDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	cases, err := d.cases()
	if err != nil {
		t.Fatal(err)
	}
	store := &Local{}
	store.Seed(context.Background(), "test", vectors(cases))
	f := &simulatedTeam{byName: map[string][]string{}}
	a := &App{db: d, cases: cases, search: &Search{Store: store, Namespace: "test", Cases: cases}, storeMode: "Pinecone · test", team: Fly{f, func(context.Context, string, string) error { return nil }}, teamMode: "Test doubles", review: f.model, modelMode: "Test"}
	return a
}
func replay(t *testing.T, a *App, q *Request) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/replay", nil)
	if q != nil {
		req = httptest.NewRequest("POST", "/api/replay", strings.NewReader(encode(q)))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	return w.Body.String()
}
func TestApp(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "VitalFork") {
		t.Error("assets missing")
	}
	q := Request{Case: ids[0], Preferred: "Compare", Cursor: 300, Action: "Compare"}
	var body struct {
		Run     Run
		Rules   []Result
		History []History
	}
	raw := replay(t, a, &q)
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	if body.Run.Gap == nil || *body.Run.Gap != 105 || len(body.History) != 1 {
		t.Fatal(raw)
	}
	r := body.Run
	a.search.Store = Pinecone{}
	a.storeMode = "Pinecone"
	q.Action = "Similar"
	var other struct {
		Rules   []Result
		Matches Matches
	}
	raw = replay(t, a, &q)
	json.Unmarshal([]byte(raw), &other)
	if !strings.Contains(other.Matches.Message, "unavailable") || encode(body.Rules) != encode(other.Rules) || !strings.Contains(raw, "cached") {
		t.Error("retrieval affected replay or cache miss")
	}
	q.Cursor = 130
	q.Action = "Inspect"
	raw = replay(t, a, &q)
	for _, hidden := range []string{"hr-1000", "sbp-1100", "hr-1200", `"Gap":105`} {
		if strings.Contains(raw, hidden) {
			t.Error("future leaked", hidden)
		}
	}
	q.Run = r.ID
	if _, err := a.state(context.Background(), q); err == nil {
		t.Error("future run opened")
	}
	q.Run = ""
	q.Action = ""
	q.Case = ids[1]
	q.Preferred = "Ablate"
	replay(t, a, &q)
	a.db.Close()
	b := testApp(t, dir)
	raw = replay(t, b, nil)
	if !strings.Contains(raw, `"Case":"c7b542"`) || !strings.Contains(raw, `"Preferred":"Ablate"`) {
		t.Fatal("missing preferences")
	}
	q.Case = ids[0]
	q.Run = r.ID
	q.Cursor = 300
	if !strings.Contains(replay(t, b, &q), `"Gap":105`) {
		t.Error("missing prior run")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fakeHTTP(fn func(*http.Request) (int, string)) *http.Client {
	return &http.Client{CheckRedirect: noRedirect, Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		code, b := fn(r)
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(b)), Request: r}, nil
	})}
}
func TestGateway(t *testing.T) {
	disc := `{"match":"connected","connector":{"account":"demo","gateway_base_url":"http://sprite.internal/v1/gateway/openai/v1","usage_snippet":"$gateway/responses"}}`
	for _, bad := range []string{"", strings.Replace(disc, "connected", "restricted", 1), strings.Replace(disc, "sprite.internal", "evil.test", 1), strings.Replace(disc, "demo", "other", 1), strings.Replace(disc, "responses", "completions", 1)} {
		if _, err := parseGateway([]byte(bad), "openai", "demo"); err == nil {
			t.Error("discovery accepted", bad)
		}
	}
	g, err := parseGateway([]byte(disc), "openai", "demo")
	if err != nil {
		t.Fatal(err)
	}
	g.client = fakeHTTP(func(r *http.Request) (int, string) { return 403, "denied" })
	if _, err = g.call(context.Background(), "responses", obj{}, &obj{}); err == nil {
		t.Error("denial ignored")
	}
	cc := collection()
	rc := &requestContext{context.Background(), cc[0], 300, &Search{Cases: cc}}
	r := compare(cc[0], 300, Plan{})
	for _, tc := range [][2]string{{"compare_rules", `{"rule":"X"}`}, {"explain_run", `{"cursor":720}`}, {"list_cases", "null"}, {"ablate_signal", `{"signal":"x"}`}, {"find_similar_cases", `{"count":4}`}, {"shell", "{}"}} {
		if _, _, err = tool(rc, r, tc[0], tc[1]); err == nil {
			t.Error("invalid call")
		}
	}
	n := 0
	g.client = fakeHTTP(func(req *http.Request) (int, string) {
		n++
		body, _ := io.ReadAll(req.Body)
		if req.Header.Get("Authorization") != "" || !strings.HasSuffix(req.URL.Path, "/v1/responses") || !strings.Contains(string(body), `"store":false`) {
			t.Error("request policy")
		}
		if n == 1 {
			return 200, `{"output":[{"type":"function_call","name":"compare_rules","call_id":"id123","arguments":"{}"}]}`
		}
		if !strings.Contains(string(body), `"function_call_output"`) || strings.Count(string(body), "id123") != 2 {
			t.Error("missing call match")
		}
		return 200, encode(obj{"output": []obj{{"type": "message", "content": []obj{{"type": "output_text", "text": encode(answer{"Compare", alertTime(r.Branches[0].Result.Alert), alertTime(r.Branches[1].Result.Alert), []string{"hr-1200"}})}}}}})
	})
	if err = reason(rc, &r, "Compare", g); err != nil || n != 2 {
		t.Fatal(err)
	}
	if validateAnswer(`{"Action":"Inspect","Citations":["fake"]}`, "Inspect", r, map[string]bool{}) == nil {
		t.Error("invented citation")
	}
}
func TestGatewayStore(t *testing.T) {
	for _, name := range []string{"describe", "query", "upsert"} {
		t.Setenv("VITALFORK_PINECONE_"+strings.ToUpper(name)+"_PATH", "/index/demo/"+name)
	}
	t.Setenv("VITALFORK_PINECONE_INDEX", "demo")
	g, err := parseGateway([]byte(`{"match":"connected","connector":{"account":"dev","gateway_base_url":"http://sprite.internal/v1/gateway/pinecone","usage_snippet":"/index/demo/describe /index/demo/query /index/demo/upsert"}}`), "pinecone", "dev")
	if err != nil {
		t.Fatal(err)
	}
	cases := collection()
	vs := vectors(cases)
	g.client = fakeHTTP(func(r *http.Request) (int, string) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential sent")
		}
		switch filepath.Base(r.URL.Path) {
		case "describe":
			return 200, `{"dimension":15,"metric":"euclidean","name":"demo","vector_type":"dense","status":{"ready":true}}`
		case "upsert":
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), "hr-1000") {
				t.Fatal("raw data")
			}
			return 200, fmt.Sprintf(`{"upsertedCount":%d}`, len(vs))
		default:
			return 403, "denied"
		}
	})
	p := Pinecone{G: g}
	if err = p.Seed(context.Background(), "demo", vs); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Query(context.Background(), "demo", vs[0], 3); err == nil {
		t.Fatal("denial ignored")
	}
}

// Feed the bundled UI real handler responses using test-only provider doubles.
func TestDashboard(t *testing.T) {
	a := testApp(t, t.TempDir())
	states := map[string]json.RawMessage{}
	states["initial"] = json.RawMessage(replay(t, a, nil))
	for _, at := range []int{135, 180, 130} {
		q := Request{Case: ids[0], Cursor: at, Preferred: "Compare", Action: "Investigate"}
		states[fmt.Sprintf("run%d", at)] = json.RawMessage(replay(t, a, &q))
		if at == 135 {
			var resp struct{ Run Run }
			json.Unmarshal(states["run135"], &resp)
			q.Action = ""
			q.Run = resp.Run.ID
			states["reopen"] = json.RawMessage(replay(t, a, &q))
		}
	}
	states["late"] = json.RawMessage(replay(t, a, &Request{Case: ids[0], Cursor: 300, Preferred: "Compare"}))
	states["run300"] = json.RawMessage(replay(t, a, &Request{Case: ids[0], Cursor: 300, Preferred: "Compare", Action: "Compare"}))
	states["rewind"] = json.RawMessage(replay(t, a, &Request{Case: ids[0], Cursor: 130, Preferred: "Compare"}))
	cmd := exec.Command("node", "../../web/render-test.cjs")
	cmd.Stdin = strings.NewReader(encode(states))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %.1200s", err, out)
	}
	t.Log(string(out))
}

func TestFontsServed(t *testing.T) {
	a := &App{}
	for _, name := range []string{"/inter.woff2", "/jakarta.woff2"} {
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, httptest.NewRequest("GET", name, nil))
		if w.Code != 200 || w.Header().Get("Content-Type") != "font/woff2" || w.Body.Len() == 0 {
			t.Fatal(name, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}
}
