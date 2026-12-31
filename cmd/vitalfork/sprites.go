package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Only the agent has this file. Never pass its contents to exec, the UI or a fork.
type spritesAPI struct {
	token  string
	client *http.Client
}

func cloudTeam() (Fly, error) {
	token, err := os.ReadFile(liveDir + "/controller.token")
	if err != nil || strings.TrimSpace(string(token)) == "" {
		return Fly{}, fmt.Errorf("missing scoped controller token")
	}
	api := &spritesAPI{strings.TrimSpace(string(token)), &http.Client{CheckRedirect: noRedirect, Timeout: 70 * time.Second}}
	return Fly{api, api.fork}, nil
}

type flyEvent struct {
	Type, Stdout, Stderr string
	Checkpoints          []checkpointInfo
	Error                json.RawMessage
	Sprite               struct{ Name string }
	Exit                 *int `json:"exit_status"`
	Truncated            bool
}

type checkpointInfo struct {
	ID, Comment string
	Automatic   bool `json:"is_auto"`
}

// The list response is JSON, unlike create/fork/exec progress streams.
func readCheckpoints(rd io.Reader) (flyEvent, error) {
	var result flyEvent
	data, err := io.ReadAll(rd)
	if err != nil {
		return result, err
	}
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '[' {
		err = json.Unmarshal(data, &result.Checkpoints)
	} else {
		err = json.Unmarshal(data, &result)
	}
	if err != nil || result.Checkpoints == nil || len(result.Error) > 0 && string(result.Error) != "null" {
		return flyEvent{}, fmt.Errorf("invalid template checkpoint list")
	}
	return result, nil
}

// Sprites 2 returns NDJSON. HTTP 200 may still contain a terminal error.
func (api *spritesAPI) call(ctx context.Context, method, name, path string, body any) (flyEvent, int, error) {
	var result flyEvent
	if name != templateName && !roleBranch.MatchString(name) {
		return result, 0, fmt.Errorf("invalid target")
	}
	var data io.Reader
	if body != nil {
		data = strings.NewReader(encode(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.sprites.dev/v1/sprites/"+name+path, data)
	if err != nil {
		return result, 0, err
	}
	req.Header.Set("Sprites-Api-Version", "2026-12-01")
	req.Header.Set("Authorization", "Bearer "+api.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := api.client.Do(req)
	if err != nil {
		return result, 0, fmt.Errorf("Fly request failed for %s%s", name, path)
	}
	defer res.Body.Close()
	status := res.StatusCode
	if status < 200 || status >= 300 {
		return result, status, fmt.Errorf("Fly %s %s%s HTTP %d", method, name, path, status)
	}
	if status == 204 && method == "DELETE" {
		return result, status, nil
	}
	rd := &io.LimitedReader{R: res.Body, N: 2 << 20}
	if method == "GET" && path == "/checkpoints" {
		list, err := readCheckpoints(rd)
		return list, status, err
	}
	dec := json.NewDecoder(rd)
	for {
		var event flyEvent
		err = dec.Decode(&event)
		if err == io.EOF && rd.N > 0 {
			break
		}
		if err != nil || event.Type == "error" || (len(event.Error) > 0 && string(event.Error) != "null") {
			return result, status, fmt.Errorf("Fly operation failed for %s%s", name, path)
		}
		result = event
	}
	return result, status, nil
}

func (api *spritesAPI) Exec(ctx context.Context, name, payload string, args ...string) ([]byte, error) {
	// argv is passed directly. Inputs are validated synthetic packets only.
	argv := append([]string{workerPath}, args...)
	event, _, err := api.call(ctx, "POST", name, "/exec", obj{"argv": append(argv, payload), "dir": liveDir, "stream": false, "timeout_ms": 30000})
	if err != nil {
		return nil, err
	}
	if event.Type != "exec" || event.Exit == nil {
		return nil, fmt.Errorf("missing Fly command completion on %s", name)
	}
	if event.Truncated {
		return nil, fmt.Errorf("truncated Fly command output on %s", name)
	}
	if *event.Exit != 0 {
		// Never echo arbitrary stderr, worker arguments, or chart content.
		reason := "worker command failed"
		switch s := strings.TrimSpace(event.Stderr); s {
		case "cannot verify worker connector isolation", "remove connector access from the template and workers",
			"invalid worker arguments", "invalid frozen record", "cannot read frozen record",
			"invalid role", "invalid sections", "unknown section", "unknown peer",
			"claim wording rejected", "uncertainty wording rejected", "missing citations", "too many citations",
			"unknown or duplicate citation", "invalid observation count":
			reason = s
		}
		return nil, fmt.Errorf("%s on %s (exit %d)", reason, name, *event.Exit)
	}
	return []byte(event.Stdout), nil
}
func (api *spritesAPI) Checkpoint(ctx context.Context, id string) (string, error) {
	if !cpPattern.MatchString(id) || !strings.HasPrefix(id, "vitalfork-") {
		return "", fmt.Errorf("invalid checkpoint")
	}
	if _, _, err := api.call(ctx, "POST", templateName, "/checkpoint", obj{"id": id, "comment": id}); err != nil {
		return "", err
	}
	// Match this run only. A named checkpoint need not repeat its ID
	// in the optional comment. A generated vN requires the exact run marker.
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(attempt) * 250 * time.Millisecond):
			}
		}
		list, _, err := api.call(ctx, "GET", templateName, "/checkpoints", nil)
		if err != nil {
			return "", err
		}
		found, err := matchCheckpoint(list.Checkpoints, id)
		if err != nil || found != "" {
			return found, err
		}
	}
	return "", fmt.Errorf("checkpoint %s absent from template list after creation", id)
}

func matchCheckpoint(list []checkpointInfo, marker string) (string, error) {
	var found string
	for _, cp := range list {
		if cp.ID != marker && cp.Comment != marker {
			continue
		}
		if cp.Automatic || !cpPattern.MatchString(cp.ID) ||
			(cp.ID != marker && strings.HasPrefix(cp.ID, "vitalfork-")) ||
			(cp.Comment != "" && cp.Comment != marker) || found != "" {
			return "", fmt.Errorf("ambiguous or conflicting checkpoint for %s", marker)
		}
		found = cp.ID
	}
	return found, nil
}
func (api *spritesAPI) fork(ctx context.Context, cp, name string) error {
	if !roleBranch.MatchString(name) || !cpPattern.MatchString(cp) {
		return fmt.Errorf("invalid fork")
	}
	event, _, err := api.call(ctx, "POST", templateName, "/fork", obj{"id": cp, "new_sprite_name": name})
	if err != nil || event.Type != "fork" || event.Sprite.Name != name {
		fmt.Fprintln(os.Stderr, "Fork ownership unconfirmed, inspect", name)
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected fork identity")
	}
	return nil
}
func (api *spritesAPI) Destroy(ctx context.Context, name string) error {
	if !roleBranch.MatchString(name) {
		return fmt.Errorf("not an investigation branch")
	}
	_, status, err := api.call(ctx, "DELETE", name, "", nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("unconfirmed delete")
	}
	return nil
}
