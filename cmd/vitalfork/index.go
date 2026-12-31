package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Only the deployment command is allowed to create an index. A denied
// description, an incompatible index or a timeout must never trigger a write.
func connectIndex(ctx context.Context, g *Gateway, setup bool) error {
	created := false
	for {
		var info struct {
			Name, Metric, Host string
			Dimension          int
			Type               string `json:"vector_type"`
			Status             struct{ Ready bool }
		}
		trace, err := g.call(ctx, "describe", nil, &info)
		if err != nil && trace.Status == 404 && setup && !created {
			created = true
			fmt.Println("Creating Pinecone serverless index", g.index)
			_, err = g.call(ctx, "create", obj{"name": g.index, "dimension": dimensions, "metric": "euclidean", "vector_type": "dense", "spec": obj{"serverless": obj{"cloud": "aws", "region": "us-east-1"}}}, &obj{})
			if err != nil {
				return fmt.Errorf("create Pinecone index: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("describe Pinecone index: %w", err)
		} else {
			if info.Name != g.index || info.Dimension != dimensions || info.Metric != "euclidean" || info.Type != "dense" {
				return fmt.Errorf("incompatible Pinecone index, expected %s, dense, dimension %d, euclidean. Delete the index in Pinecone and deploy again to recreate it", g.index, dimensions)
			}
			if info.Status.Ready {
				if g.routes["query"] != "" && (!setup || g.routes["upsert"] != "") {
					return nil
				}
				return indexGateway(ctx, g, info.Host)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Pinecone index not ready")
		case <-time.After(2 * time.Second):
		}
	}
}

// Some Fly connectors provide named-index routes. Otherwise Pinecone has a
// separate data host. Bind only to the exact host returned by description.
func indexGateway(ctx context.Context, g *Gateway, host string) error {
	if !regexp.MustCompile(`^[a-z0-9-]+([.][a-z0-9-]+)*[.]pinecone[.]io$`).MatchString(host) || !strings.HasPrefix(host, g.index+"-") {
		return fmt.Errorf("invalid Pinecone data host")
	}
	b, err := exec.CommandContext(ctx, "sprite-env", "connectors", "find", host).Output()
	var d flyDiscovery
	if err != nil || json.Unmarshal(b, &d) != nil || d.Match != "connected" || d.Connector.Upstream != host {
		return fmt.Errorf("grant vital-agent a Fly Custom API connector for https://%s with Api-Key authentication, /query and /vectors/upsert, then repeat setup", host)
	}
	u, err := url.Parse(d.Connector.Base)
	if err != nil || u.Scheme != "http" || u.Host != "sprite.internal" || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/v1/gateway/") || !routePath.MatchString(u.Path) {
		return fmt.Errorf("invalid Pinecone data gateway")
	}
	base := strings.TrimRight(u.String(), "/")
	g.routes["query"] = base + "/query"
	g.routes["upsert"] = base + "/vectors/upsert"
	return nil
}
