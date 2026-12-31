package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
)

const templateName = "vital-fork-template"
const liveDir = "/home/sprite/.vitalfork-investigators"
const workerPath = liveDir + "/vitalfork"
const liveMode = "OpenAI · Fly Sprites"

var cpPattern = regexp.MustCompile(`^(v[0-9]+|vitalfork-[a-f0-9]{12})$`)

func freeze(rd io.Reader) error {
	var in Input
	if err := json.NewDecoder(io.LimitReader(rd, 65536)).Decode(&in); err != nil {
		return err
	}
	if !validInput(in) {
		return fmt.Errorf("unknown synthetic input")
	}
	return os.WriteFile("snapshot.json", []byte(encode(in)), 0600)
}
func validInput(in Input) bool {
	if in.Case != ids[0] || in.Cutoff < 0 || in.Cutoff > 720 {
		return false
	}
	if !validPacket(in) || !in.Variant.valid() {
		return false
	}
	want := input(scenario(0), in.Cutoff)
	for _, pair := range [][2][]Event{{in.Admission, want.Admission}, {in.Suffix, want.Suffix}} {
		if len(pair[0]) != len(pair[1]) {
			return false
		}
		for i, e := range pair[0] {
			if !validID.MatchString(e.Version) {
				return false
			}
			e.Version = "1"
			if e != pair[1][i] {
				return false
			}
		}
	}
	return true
}

type spriteClient interface {
	Exec(context.Context, string, string, ...string) ([]byte, error)
	Checkpoint(context.Context, string) (string, error)
	Destroy(context.Context, string) error
}
type Fly struct {
	Client spriteClient
	Fork   func(context.Context, string, string) error
}

func (Fly) Name() string { return "Fly Sprites" }
func (f Fly) Prepare(ctx context.Context, in Input, id string) (string, error) {
	if _, err := f.Client.Exec(ctx, templateName, encode(in), "freeze"); err != nil {
		return "", &replayFailure{502, "Could not freeze the template input.", err}
	}
	cp, err := f.Client.Checkpoint(ctx, "vitalfork-"+id)
	if err != nil {
		return "", &replayFailure{502, "Template checkpoint failed.", err}
	}
	if !cpPattern.MatchString(cp) {
		return "", &replayFailure{502, "Invalid checkpoint ID.", nil}
	}
	return cp, nil
}
