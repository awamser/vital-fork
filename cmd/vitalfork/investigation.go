package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Persist the interpreted parameters, never the free-form text.
type Request struct {
	Case, Action, Preferred, Run, Question, Previous string
	Cursor                                           int
}
type Plan struct {
	Action, Signal string
	Count, Delay   int
	Detail         bool
}

// Only normalized instructions accompany the frozen observations into workers.
type Variant struct {
	Action, Signal string
	Delay          int
}

func (p Plan) matchCount() int {
	if p.Count < 1 || p.Count > 5 {
		return 3
	}
	return p.Count
}
func (p Plan) variant() *Variant {
	if p.Action != "Timing" && p.Action != "Omit" {
		return nil
	}
	return &Variant{p.Action, p.Signal, p.Delay}
}
func (v *Variant) valid() bool {
	if v == nil {
		return true
	}
	signal := slices.Contains(signals, v.Signal)
	return v.Action == "Timing" && v.Delay >= 0 && v.Delay <= 120 && (slices.Contains(vitals, v.Signal) || v.Signal == "") ||
		v.Action == "Omit" && v.Delay == 0 && signal
}

// Rewrite only the released prefix, never an unreleased observation.
func (v *Variant) apply(ev []Event, t int) ([]Event, bool) {
	if v == nil || !v.valid() {
		return nil, false
	}
	var out []Event
	changed := false
	for _, e := range ev {
		if e.Released > t || e.Measured > t {
			continue
		}
		if v.Action == "Omit" && e.Signal == v.Signal {
			changed = true
			continue
		}
		if v.Action == "Timing" && e.Measured == 120 && (v.Signal == "" || e.Signal == v.Signal) {
			changed = true
			e.Released = e.Measured + v.Delay
		}
		out = append(out, e)
	}
	return prefix(out, t), changed
}

type Change struct {
	Baseline, Current Event
	Delta             float64
	Qualifies         bool
}
type Scenario struct {
	Label  string
	Events []Event
	Rules  []Result
	Hash   string
}
type Investigation struct {
	Plan        Plan
	Title, Text string
	Changes     []Change
	Scenario    *Scenario
	Evidence    []string
}

var actions = []string{"Investigate", "Inspect", "Changes", "Compare", "Ablate", "Similar", "Timing", "Omit", "Explain"}
var requiredTool = map[string]string{"Investigate": "investigate_hypotheses", "Inspect": "inspect_as_of", "Changes": "admission_changes", "Compare": "compare_rules", "Ablate": "ablate_signal", "Similar": "find_similar_cases", "Timing": "simulate_release", "Omit": "omit_signal", "Explain": "explain_run"}
var signalName = map[string]string{"hr": "heart rate", "rr": "respiratory rate", "sbp": "systolic blood pressure", "temp": "temperature", "wbc": "white cell count"}
var signalPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\b(hr|heart ?rate|pulse|heartbeat)\b`),
	regexp.MustCompile(`\b(rr|respiratory( rate)?|respiration( rate)?|breathing( rate)?|breaths)\b`),
	regexp.MustCompile(`\b(sbp|bp|blood pressure|systolic( pressure)?|pressure)\b`),
	regexp.MustCompile(`\b(temp|temperature|fever)\b`),
	regexp.MustCompile(`\b(wbc|white (blood )?cell( count)?s?|blood count)\b`),
}
var durationPattern = regexp.MustCompile(`\b([0-9]+)[ -]*(min(ute)?s?|m)\b`)
var clockPattern = regexp.MustCompile(`\b([0-9]{1,2}):([0-9]{2})\b`)
var numberPattern = regexp.MustCompile(`\b([0-9]+|one|two|three|four|five|six|seven|eight|nine|ten)\b`)
var allWord = regexp.MustCompile(`\ball\b`)
var unsupported = regexp.MustCompile(`\b(diagnos\w*|prescribe|disease|treat\w*|medication|dose|prognos\w*|sql|prompt|api key|password|tomorrow|predict\w*|forecast|oxygen)\b`)

const questionHelp = "Try asking about changes since admission, the first alert, similar visits, a missing vital sign or the 10:00 release delay."

func containsOne(s string, terms ...string) bool {
	for _, v := range terms {
		if strings.Contains(s, v) {
			return true
		}
	}
	return false
}
func interpret(q Request, prior *Investigation) (Plan, string) {
	plan := Plan{Action: q.Action, Count: 3}
	if q.Question == "" {
		if q.Action == "Investigate" {
			plan.Count = 5
		}
		if q.Action == "Omit" {
			return Plan{}, "Choose a signal to remove."
		}
		return plan, ""
	}
	text := strings.ToLower(strings.TrimSpace(q.Question))
	text = strings.NewReplacer("’", "'", "heart-rate", "heart rate", "blood-pressure", "blood pressure", "respiratory-rate", "respiratory rate").Replace(text)
	if len(text) > 480 || unsupported.MatchString(text) || containsOne(text, "https://", "http://", "sk-") {
		return Plan{}, questionHelp
	}
	if chartQuestion(text) {
		return Plan{Action: "Investigate", Count: 5}, ""
	}
	has := func(words ...string) bool { return containsOne(text, words...) }
	var sigs []string
	for j, re := range signalPatterns {
		if re.MatchString(text) {
			sigs = append(sigs, signals[j])
		}
	}
	if len(sigs) == 1 {
		plan.Signal = sigs[0]
	}
	delay := durationPattern.FindStringSubmatch(text)
	priorTiming := prior != nil && prior.Plan.Action == "Timing"
	timing := strings.Contains(" "+text, " on time") || has("immediat", "right away", "instantly", "no delay", "without delay", "as soon", "earlier arrival", "no lag", "at measurement", "real time", "arrived at 10:00", "released at 10:00") || len(delay) > 0 && (priorTiming || has("delay", "late", "arriv", "release", "lag", "wait", "earlier", "sooner"))
	for _, m := range clockPattern.FindAllStringSubmatch(text, -1) {
		h, _ := strconv.Atoi(m[1])
		mm, _ := strconv.Atoi(m[2])
		if mm >= 60 || h < 8 || h > 20 {
			return Plan{}, "Use a valid time on the replay clock."
		}
		minute := (h-8)*60 + mm
		if timing && minute != 120 {
			return Plan{}, "I can vary the 10:00 batch. Try “What if it arrived 30 minutes late?”"
		}
		if !timing && minute != q.Cursor && !(minute == 0 && has("since", "from")) {
			return Plan{}, "Move the replay clock to that time first. I only use the selected cutoff."
		}
	}
	switch {
	case prior != nil && prior.Plan.Action == "Similar" && has("why", "explain") && !has("rule", "alert"):
		plan = prior.Plan
		plan.Detail = true
	case has("similar", "closest", "nearest", "look alike", "like this", "other patients", "other visits", "other cases", "other encounters", "looked like", "same pattern") || prior != nil && prior.Plan.Action == "Similar" && (has("top ", "more matches") || has("show me ") && numberPattern.MatchString(text)):
		plan.Action = "Similar"
		if allWord.MatchString(text) || has("five", "more matches") {
			plan.Count = 5
		} else if has("closest", "nearest", "most similar") {
			plan.Count = 1
		}
		if n := numberPattern.FindString(clockPattern.ReplaceAllString(text, "")); n != "" {
			i := slices.Index([]string{"", "one", "two", "three", "four", "five"}, n)
			if i < 0 {
				i, _ = strconv.Atoi(n)
			}
			if i < 1 || i > 5 {
				return Plan{}, "There are five other synthetic visits. Ask for one to five matches."
			}
			plan.Count = i
		}
	case timing:
		plan.Action = "Timing"
		if slices.Contains(sigs, "temp") || slices.Contains(sigs, "wbc") {
			return Plan{}, "Release timing covers the 10:00 heart rate, respiratory rate and systolic pressure readings. Try omitting temperature or white cell count instead."
		}
		if priorTiming && len(sigs) == 0 && !has("batch", "readings", "observations", "all") {
			plan.Signal = prior.Plan.Signal
		}
		if len(delay) > 0 {
			n, err := strconv.Atoi(delay[1])
			if err != nil || n > 120 {
				return Plan{}, "Use a delay from 0 to 120 minutes after measurement."
			}
			if has("earlier", "sooner") && n <= 15 && !priorTiming {
				n = 15 - n
			} else if has("earlier", "sooner", "extra", "additional") {
				return Plan{}, "Specify the total delay from 10:00, for example “30 minutes late”."
			}
			plan.Delay = n
		}
		if len(sigs) > 1 {
			return Plan{}, "Change one signal at a time, or ask about the entire 10:00 batch."
		}
	case has("mattered", "matters", "each signal", "each vital", "one at a time", "most important", "biggest impact", "most impact", "ablat", "each reading"):
		plan.Action = "Ablate"
		plan.Signal = ""
	case has("without", "missing", "remove", "exclude", "ignore", "omit", "wasn't available", "no heart", "no blood", "no respiratory", "unavailable", "didn't have", "never arrived", "no hr", "no rr", "no bp", "no temp", "no white", "no wbc") || prior != nil && (prior.Plan.Action == "Omit" || prior.Plan.Action == "Ablate") && plan.Signal != "" && has("what about", "how about", "instead", "and "):
		if len(sigs) != 1 {
			return Plan{}, "Choose one signal to omit, such as heart rate, temperature or white cell count."
		}
		plan.Action = "Omit"
	case has("changed", "change", "since admission", "trend", "baseline", "difference from", "delta", "going up", "going down", "increased", "decreased") && !has("compare both", "compare the rules"):
		plan.Action = "Changes"
	case has("why", "explain", "how come", "which readings", "what triggered", "what caused", "evidence", "how did"):
		if prior != nil && !has("rule a", "rule b") && (prior.Plan.Action == "Timing" || prior.Plan.Action == "Omit" || prior.Plan.Action == "Ablate" || prior.Plan.Action == "Similar") {
			plan = prior.Plan
			plan.Detail = true
			return plan, ""
		}
		plan.Action = "Explain"
	case has("sepsis", "sirs", "screen", "rule c", "compar", "alert", "trigger", "rule a", "rule b", "both rules", "fired", "first fire", "which rule", "time gap"):
		plan.Action = "Compare"
	case has("know", "knew", "observations", "readings", "available", "vitals", "vital signs", "status", "summary", "summari", "happened", "release", "delay", "measured", "measurements") || plan.Signal != "":
		plan.Action = "Inspect"
	default:
		return Plan{}, questionHelp
	}
	if plan.Action != "Timing" && plan.Action != "Omit" && plan.Action != "Changes" && plan.Action != "Inspect" {
		plan.Signal = ""
	}
	return plan, ""
}

func at(t int) string { return start.Add(time.Duration(t) * time.Minute).Format("15:04") }
func ruleTime(r Result) string {
	if r.Alert == nil {
		return "No alert by cutoff"
	}
	return at(r.Alert.At)
}
func ruleDifference(before, after Result) string {
	if before.Alert == nil || after.Alert == nil {
		return ""
	}
	n := after.Alert.At - before.Alert.At
	if n == 0 {
		return "unchanged"
	}
	if n < 0 {
		return fmt.Sprintf("%d min earlier", -n)
	}
	return fmt.Sprintf("%d min later", n)
}
func (i *Investigation) cite(ids ...string) {
	for _, id := range ids {
		if id != "" && !slices.Contains(i.Evidence, id) {
			i.Evidence = append(i.Evidence, id)
		}
	}
}
func investigate(r Run, p Plan, m Matches) *Investigation {
	t := r.Input.Cutoff
	ev := append(slices.Clone(r.Input.Admission), r.Input.Suffix...)
	base, now := baseline(ev), latest(ev, t)
	i := &Investigation{Plan: p}
	switch p.Action {
	case "Changes", "Inspect":
		i.Title = "What changed since admission?"
		if p.Action == "Inspect" {
			i.Title = "What did we know?"
		}
		if p.Signal != "" {
			i.Title = "Show " + signalName[p.Signal] + " since admission"
		}
		votes := 0
		for j, s := range signals {
			a, ok := base[s]
			v, found := now[s]
			if !ok || !found {
				continue
			}
			change := tenth(v.Value - a.Value)
			yes := screens(v.Value, s)
			if j < len(vitals) {
				if yes = passes(change, changes[j], j); yes {
					votes++
				}
			}
			if p.Signal != "" && s != p.Signal {
				continue
			}
			i.Changes = append(i.Changes, Change{a, v, change, yes})
			i.cite(v.ID, a.ID)
		}
		if len(i.Changes) == 0 {
			i.Text = "No fresh reading at this cutoff. Vital signs expire 90 minutes after measurement, temperature after 4 hours and white cell count after 12 hours."
			break
		}
		if p.Action == "Inspect" {
			i.Text = fmt.Sprintf("%d observations released. The latest batch arrived at %s.", len(ev), at(ev[len(ev)-1].Released))
			if t >= 120 && t < 135 {
				i.Text += " The scheduled 10:00 readings are still unavailable."
			}
		} else {
			i.Text = fmt.Sprintf("At %s, %d of 3 vital signs meet Rule B’s change thresholds. It takes two to trigger an alert.", at(t), votes)
		}
	case "Timing", "Omit":
		title := "10:00 batch"
		if p.Signal != "" {
			title = "10:00 " + signalName[p.Signal]
		}
		label := fmt.Sprintf("%s · %d min delay", title, p.Delay)
		i.Title = fmt.Sprintf("What if the %s arrived %d minutes late?", title, p.Delay)
		if p.Delay == 0 {
			i.Title = "What if the " + title + " arrived immediately?"
		}
		if p.Action == "Omit" {
			i.Title = "What if " + signalName[p.Signal] + " were missing?"
			label = "Without " + signalName[p.Signal]
		}
		branch, changed := r.Input.Variant.apply(ev, t)
		if !changed {
			i.Text = "The 10:00 readings haven’t been released at this cutoff. Advance until they appear, then try this scenario again."
			break
		}
		sim := &Scenario{Label: label, Events: branch, Hash: hash([]any{engine, r.Input.Variant, t, branch})}
		if p.Action == "Timing" {
			for _, e := range ev {
				if e.Measured == 120 && (p.Signal == "" || e.Signal == p.Signal) {
					i.cite(e.ID)
				}
			}
		}
		for _, br := range r.Branches {
			if br.WhatIf == nil {
				i.Text = "No verified scenario at this cutoff."
				return i
			}
			result := *br.WhatIf
			sim.Rules = append(sim.Rules, result)
			if result.Alert != nil {
				i.cite(result.Alert.Evidence...)
			}
		}
		i.Scenario = sim
		first := firstRule(sim.Rules[0], sim.Rules[1])
		recorded := firstRule(r.Branches[0].Result, r.Branches[1].Result)
		if first.Alert == nil {
			i.Text = "Neither Rule A nor Rule B would alert by " + at(t) + "."
			if recorded.Alert != nil {
				i.Text += " The recorded first alert was at " + ruleTime(recorded) + "."
			}
			i.Text += screenText(sim.Rules[2])
			if p.Detail {
				i.Text += " Rule A needs one fixed threshold. Rule B needs two qualifying changes from admission in the available readings."
			}
			break
		}
		i.Text = "Of Rules A and B, the first alert would come from Rule " + first.Rule + " at " + ruleTime(first)
		if diff := ruleDifference(recorded, first); diff != "" && diff != "unchanged" {
			i.Text += ", " + diff + " than recorded"
		}
		i.Text += "." + screenText(sim.Rules[2])
		if p.Detail {
			i.Title = "Why? " + label
			for _, result := range sim.Rules {
				if result.Alert != nil && result.Alert.At == first.Alert.At {
					i.Text += " " + triggerReason(branch, result)
				}
			}
			if p.Action == "Timing" {
				i.Text += " The replay checks thresholds when readings become available."
			}
		}
	case "Similar":
		i.Title = fmt.Sprintf("Find %d similar visits", p.Count)
		if p.Count == 1 {
			i.Title = "Find the closest visit"
		}
		if len(m.Hits) == 0 {
			i.Text = m.Message
			break
		}
		best := m.Hits[0]
		last := best.Diff[len(best.Diff)-len(signals):]
		i.Text = fmt.Sprintf("%s is closest at %s. I compared changes from admission at %s, %s and %s.", best.Label, at(m.At), at(m.At-60), at(m.At-30), at(m.At))
		if p.Detail {
			i.Title = "Why is " + best.Label + " closest?"
			i.Text += fmt.Sprintf(" Its distance is %.3f across %d scaled changes. At %s the differences are heart rate %+g, respiratory rate %+g, systolic pressure %+g, temperature %+g and white cell count %+g.", best.Distance, dimensions, at(m.At), last[0].Delta, last[1].Delta, last[2].Delta, last[3].Delta, last[4].Delta)
		}
		for _, d := range last {
			i.cite(d.Active.ID, d.Reference.ID)
		}
	case "Ablate":
		if p.Detail {
			i.Title = "Why did removing a signal matter?"
			i.Text = "Rule B needs two changes at once. Removing one qualifying signal can postpone the alert until another qualifies."
			break
		}
		i.Title = "Which signal mattered most?"
		i.Text = "I reran Rule B without each signal, one at a time. A missing alert has no measurable delay."
	case "Compare", "Explain":
		i.Title = "Compare the rules from admission"
		if p.Action == "Explain" {
			i.Title = "Why did the rules behave this way?"
		}
		var sentences []string
		for _, br := range r.Branches {
			a := br.Result.Alert
			if a == nil {
				continue
			}
			i.cite(a.Evidence...)
			sentences = append(sentences, triggerReason(ev, br.Result))
		}
		i.Text = strings.Join(sentences, " ")
		if i.Text == "" {
			i.Text = "No rule has triggered. Rule A needs one fixed limit, Rule B needs two changes from admission and Rule C needs two SIRS limits."
		}
		if r.Branches[2].Result.Alert != nil {
			i.Text += " Rule C is an unvalidated screen. Meeting it does not establish sepsis."
		}
	}
	return i
}

func screenText(r Result) string {
	if r.Alert == nil {
		return " Rule C would not be met."
	}
	return " Rule C would be met at " + ruleTime(r) + "."
}
func firstRule(a, b Result) Result {
	if a.Alert == nil || b.Alert != nil && b.Alert.At < a.Alert.At {
		return b
	}
	if b.Alert != nil && a.Alert.At == b.Alert.At {
		a.Rule = "A and Rule B"
	}
	return a
}
func triggerReason(ev []Event, r Result) string {
	base, row := baseline(ev), latest(ev, r.Alert.At)
	var why []string
	for _, s := range signals {
		v := row[s]
		if slices.Contains(r.Alert.Evidence, v.ID) {
			switch r.Rule {
			case "A":
				why = append(why, fmt.Sprintf("%s reached %g", signalName[s], v.Value))
			case "C":
				why = append(why, fmt.Sprintf("%s was %g", signalName[s], v.Value))
			default:
				why = append(why, fmt.Sprintf("%s changed by %+g", signalName[s], v.Value-base[s].Value))
			}
		}
	}
	return "Rule " + r.Rule + " triggered at " + ruleTime(r) + " when " + strings.Join(why, " and ") + "."
}
