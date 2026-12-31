package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

func env(key, def string) string {
	if s := os.Getenv("VITALFORK_" + key); s != "" {
		return s
	}
	return def
}
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type Gateway struct {
	provider string
	routes   map[string]string
	client   *http.Client
	index    string
}

// "find" selects one connector. Candidates are suggestions, never alternate
// credentials. Only the selected connector is usable by the agent.
type flyDiscovery struct {
	Match     string
	Connector struct {
		Provider            string
		Upstream            string `json:"upstream_host"`
		ProviderAccountID   string `json:"provider_account_id"`
		ProviderAccountName string `json:"provider_account_name"`
		Account             string
		AccountID           string `json:"account_id"`
		Base                string `json:"gateway_base_url"`
		Usage               string `json:"usage_snippet"`
	}
}

// The connector's id and user_id are not provider account IDs. Only fall
// back to the old field pair if neither provider account field is populated.
func (d flyDiscovery) accountFields() (string, string) {
	c := d.Connector
	if c.ProviderAccountID != "" || c.ProviderAccountName != "" {
		return c.ProviderAccountID, c.ProviderAccountName
	}
	return c.AccountID, c.Account
}

// Bind a connector-specific gateway to its provider and, when available,
// the provider account. The workers never receive the gateway URL.
func (d flyDiscovery) gatewayPin(name string) string {
	base := strings.TrimRight(d.Connector.Base, "/")
	prefix := "http://sprite.internal/v1/gateway/" + name + "/"
	id, ok := strings.CutPrefix(base, prefix)
	id = strings.TrimSuffix(id, "/v1")
	if !ok || id == "" || id == "v1" || strings.Contains(id, "/") || !routePath.MatchString("/"+id) {
		return ""
	}
	accountID, accountName := d.accountFields()
	if accountID != "" {
		return "gateway:" + hash([]string{name, id, "id", accountID})
	}
	if accountName != "" {
		return "gateway:" + hash([]string{name, id, "name", accountName})
	}
	return "gateway:" + hash([]string{name, id})
}

func discover(ctx context.Context, name string) (*Gateway, error) {
	if name != "openai" && name != "pinecone" {
		return nil, fmt.Errorf("unsupported connector")
	}
	b, err := exec.CommandContext(ctx, "sprite-env", "connectors", "find", name).Output()
	if err != nil {
		return nil, fmt.Errorf("%s discovery failed. Run inside the authorized agent Sprite", name)
	}
	return parseGateway(b, name, env(strings.ToUpper(name)+"_ACCOUNT", ""))
}

var routePath = regexp.MustCompile(`^(/[a-zA-Z0-9_-]+)+/?$`)

// Accept whole path tokens only, never a prefix such as /responses-extra.
func mentioned(snippet, path string) bool {
	return regexp.MustCompile(`(^|[[:space:]'"$}=:]|[[:alnum:]_])` + regexp.QuoteMeta(path) + `($|[[:space:]'"?])`).MatchString(snippet)
}
func parseGateway(b []byte, name, account string) (*Gateway, error) {
	var d flyDiscovery
	if json.Unmarshal(b, &d) != nil {
		return nil, fmt.Errorf("invalid %s connector discovery", name)
	}
	if account == "" {
		id, label := d.accountFields()
		account = id
		if account == "" {
			account = label
		}
		if account == "" {
			account = d.gatewayPin(name)
		}
	}
	return d.gateway(name, account)
}

func (d flyDiscovery) gateway(name, account string) (*Gateway, error) {
	c := d.Connector
	if d.Match != "connected" || (name != "openai" && name != "pinecone") || (c.Provider != "" && !strings.EqualFold(c.Provider, name)) {
		return nil, fmt.Errorf("expected a connected %s connector", name)
	}
	accountID, accountName := d.accountFields()
	matches := accountName == account || accountID == account
	if strings.HasPrefix(account, "gateway:") {
		matches = account == d.gatewayPin(name)
	}
	if account == "" || !matches {
		return nil, fmt.Errorf("%s disconnected, restricted or unexpected account", name)
	}
	u, err := url.Parse(c.Base)
	if err != nil || u.Scheme != "http" || u.Host != "sprite.internal" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !routePath.MatchString(u.Path) || c.Usage == "" {
		return nil, fmt.Errorf("unsafe gateway or missing usage")
	}
	g := &Gateway{provider: name, routes: map[string]string{}, client: &http.Client{Timeout: 50 * time.Second, CheckRedirect: noRedirect, Transport: &http.Transport{Proxy: nil}}}
	base := strings.TrimRight(c.Base, "/")
	snippet := strings.ReplaceAll(c.Usage, base, "")
	if name == "openai" {
		path := "/v1/responses"
		if strings.HasSuffix(base, "/v1") {
			path = "/responses"
		}
		if !mentioned(snippet, path) {
			return nil, fmt.Errorf("Responses path absent from discovery")
		}
		g.routes["responses"] = base + path
	} else {
		g.index = env("PINECONE_INDEX", "vital-fork-trajectories")
		if !regexp.MustCompile(`^[a-z0-9-]{1,45}$`).MatchString(g.index) {
			return nil, fmt.Errorf("invalid index")
		}
		if c.Upstream == "api.pinecone.io" || mentioned(snippet, "/indexes") || strings.Contains(snippet, "/indexes/") {
			g.routes["create"] = base + "/indexes"
			g.routes["describe"] = base + "/indexes/" + g.index
		}
		snippet = strings.NewReplacer("{index}", g.index, "{index_name}", g.index, "<INDEX_NAME>", g.index, "$INDEX_NAME", g.index).Replace(snippet)
		for _, op := range []string{"describe", "query", "upsert"} {
			path := env("PINECONE_"+strings.ToUpper(op)+"_PATH", "")
			if path == "" {
				for _, candidate := range []string{"/indexes/" + g.index + "/query", "/indexes/" + g.index + "/vectors/upsert", "/indexes/" + g.index + "/upsert"} {
					if strings.HasSuffix(candidate, "/"+op) && mentioned(snippet, candidate) {
						path = candidate
						break
					}
				}
			}
			if path == "" {
				continue
			}
			if !routePath.MatchString(path) || !slices.Contains(strings.Split(path, "/"), g.index) || !mentioned(snippet, path) {
				return nil, fmt.Errorf("unverified named index route for %s", op)
			}
			g.routes[op] = base + path
		}
		for _, pair := range [][2]string{{"query", "upsert"}, {"query", "describe"}, {"upsert", "describe"}} {
			if g.routes[pair[0]] != "" && g.routes[pair[0]] == g.routes[pair[1]] {
				return nil, fmt.Errorf("ambiguous Pinecone routes")
			}
		}
		if g.routes["describe"] == "" {
			return nil, fmt.Errorf("Pinecone control connector must allow /indexes and index description")
		}
	}
	return g, nil
}
func (g *Gateway) call(ctx context.Context, op string, payload, dest any) (Trace, error) {
	t := Trace{Provider: g.provider, Mode: "Fly gateway", Tool: op}
	beg := time.Now()
	endpoint := g.routes[op]
	if endpoint == "" {
		return t, fmt.Errorf("missing verified %s route", op)
	}
	for i := 0; i < 3; i++ {
		var body io.Reader
		method := "GET"
		if payload != nil {
			method = "POST"
			body = strings.NewReader(encode(payload))
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
		if err != nil {
			return t, fmt.Errorf("invalid endpoint")
		}
		req.Header.Set("Content-Type", "application/json")
		if g.provider == "pinecone" {
			req.Header.Set("X-Pinecone-Api-Version", "2025-10")
		}
		resp, err := g.client.Do(req)
		t.Millis = time.Since(beg).Milliseconds()
		if err == nil {
			t.Status = resp.StatusCode
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			resp.Body.Close()
			if t.Status >= 200 && t.Status < 300 {
				if readErr != nil || json.Unmarshal(raw, dest) != nil {
					return t, fmt.Errorf("malformed %s response", op)
				}
				return t, nil
			}
			if op == "create" || (t.Status != 429 && t.Status < 500) {
				return t, fmt.Errorf("gateway %s HTTP %d", op, t.Status)
			}
		}
		if op == "create" {
			break
		}
		if i < 2 {
			select {
			case <-ctx.Done():
				return t, ctx.Err()
			case <-time.After(time.Duration(i+1) * 250 * time.Millisecond):
			}
		}
	}
	return t, fmt.Errorf("%s gateway unavailable", op)
}

type Pinecone struct {
	G   *Gateway
	Log func(Trace)
}

func (p Pinecone) call(ctx context.Context, op string, payload, dest any) error {
	if p.G == nil {
		return fmt.Errorf("Pinecone disconnected")
	}
	t, err := p.G.call(ctx, op, payload, dest)
	if p.Log != nil {
		p.Log(t)
	}
	return err
}
func (p Pinecone) Seed(ctx context.Context, ns string, vs []Vector) error {
	if p.G == nil {
		return fmt.Errorf("Pinecone disconnected")
	}
	if err := connectIndex(ctx, p.G, true); err != nil {
		return err
	}
	var result struct{ UpsertedCount int }
	if err := p.call(ctx, "upsert", obj{"namespace": ns, "vectors": vs}, &result); err != nil {
		return err
	}
	if result.UpsertedCount != len(vs) {
		return fmt.Errorf("partial upsert")
	}
	return nil
}
func (p Pinecone) Query(ctx context.Context, ns string, q Vector, k int) ([]Vector, error) {
	var result struct {
		Matches   []Vector
		Namespace string
	}
	err := p.call(ctx, "query", obj{"namespace": ns, "vector": q.Values, "topK": k, "includeMetadata": true, "filter": obj{"minute": obj{"$eq": q.Meta.Minute}, "version": obj{"$eq": feature}, "case": obj{"$ne": q.Meta.Case}}}, &result)
	if err != nil {
		return nil, err
	}
	if result.Namespace != ns || len(result.Matches) > k {
		return nil, fmt.Errorf("unexpected namespace or hit count")
	}
	return result.Matches, nil
}
func namespace() string { return "vf-" + hash([]string{env("WORKSPACE", "demo"), revision})[:20] }
func smokePine(ctx context.Context, cases []Case) error {
	g, err := discover(ctx, "pinecone")
	if err != nil {
		return err
	}
	ops := 0
	p := Pinecone{g, func(t Trace) { ops++; fmt.Println(encode(t)) }}
	ns := namespace()
	vs := vectors(cases)
	if err = p.Seed(ctx, ns, vs); err != nil {
		return err
	}
	active := getCase(cases, ids[0])
	q, _ := vector(active, 135)
	for i := 0; i < 5; i++ {
		hits, err := p.Query(ctx, ns, q, 3)
		if err != nil {
			return err
		}
		valid := len(hits) == 3
		for j, h := range hits {
			v, _ := vector(getCase(cases, ids[j+1]), 135)
			valid = valid && v.ID == h.ID && v.Meta == h.Meta
		}
		if valid {
			fmt.Printf("PASS Pinecone A/B/C at 135, %d operations, %d upserts\n", ops, len(vs))
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(i+1) * time.Second):
		}
	}
	return fmt.Errorf("Pinecone freshness or order check failed")
}
