package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type obj = map[string]any

func generate(n int) []byte {
	c := scenario(n)
	var entries []obj
	add := func(resource obj) {
		entries = append(entries, obj{"resource": resource, "fullUrl": "https://synthetic.invalid/fhir/" + resource["resourceType"].(string) + "/" + resource["id"].(string)})
	}
	ident := func(kind string) []obj {
		return []obj{{"system": "urn:vitalfork:synthetic", "value": kind + "-" + c.ID}}
	}
	p, e := "patient-"+c.ID, "encounter-"+c.ID
	subject := obj{"reference": "Patient/" + p}
	add(obj{"resourceType": "Patient", "id": p, "identifier": ident("patient")})
	add(obj{"resourceType": "Encounter", "id": e, "identifier": ident("encounter"), "subject": subject, "status": "finished", "class": obj{"system": "http://terminology.hl7.org/CodeSystem/v3-ActCode", "code": "IMP"}, "period": obj{"start": stamp(0), "end": stamp(720)}})
	for _, x := range c.Events {
		add(obj{"resourceType": "Observation", "id": x.ID, "meta": obj{"versionId": x.Version}, "status": "final", "subject": subject, "encounter": obj{"reference": "Encounter/" + e}, "effectiveDateTime": stamp(x.Measured), "issued": stamp(x.Released), "code": obj{"coding": []obj{{"system": "http://loinc.org", "code": x.Code}}}, "valueQuantity": obj{"value": x.Value, "unit": x.Unit, "code": x.Unit, "system": "http://unitsofmeasure.org"}})
	}
	b, _ := json.MarshalIndent(obj{"resourceType": "Bundle", "type": "collection", "entry": entries}, "", "  ")
	return append(b, '\n')
}

type ref struct{ Reference string }
type resource struct {
	ResourceType, ID, Status, EffectiveDateTime, Issued string
	Meta                                                struct{ VersionID string }
	Identifier                                          []struct{ System, Value string }
	Subject, Encounter                                  ref
	Code                                                struct {
		Coding []struct{ System, Code string }
	}
	ValueQuantity struct {
		Value              *float64
		Unit, Code, System string
	}
}
type bundle struct {
	ResourceType, Type string
	Total              *int
	Link               []struct{ Relation, URL string }
	Entry              []struct {
		FullURL  string
		Resource json.RawMessage
	}
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9.-]{1,64}$`)

func minute(s string) (int, error) {
	d, err := time.Parse(time.RFC3339, s)
	if err != nil || d.Before(start) || d.After(start.Add(12*time.Hour)) || d.Second() != 0 || d.Nanosecond() != 0 {
		return 0, fmt.Errorf("expected a timestamp on a fixture minute, got %q", s)
	}
	return int(d.Sub(start) / time.Minute), nil
}
func parseBundle(data []byte) ([]Event, map[string]string, error) {
	var b bundle
	if json.Unmarshal(data, &b) != nil || b.ResourceType != "Bundle" || (b.Type != "collection" && b.Type != "searchset") {
		return nil, nil, fmt.Errorf("expected FHIR collection or searchset")
	}
	if b.Total != nil && *b.Total != len(b.Entry) {
		return nil, nil, fmt.Errorf("incomplete entry count")
	}
	for _, l := range b.Link {
		if l.Relation == "next" || l.Relation == "previous" {
			return nil, nil, fmt.Errorf("incomplete pagination: export a complete Bundle")
		}
	}
	refs := map[string]string{}
	seen := map[string]string{}
	owners := map[string]resource{}
	var observations []resource
	for _, entry := range b.Entry {
		var r resource
		if json.Unmarshal(entry.Resource, &r) != nil || !validID.MatchString(r.ID) {
			return nil, nil, fmt.Errorf("invalid resource or ID")
		}
		key := r.ResourceType + "/" + r.ID
		for _, alias := range []string{key, entry.FullURL} {
			if alias != "" {
				if refs[alias] != "" && refs[alias] != key {
					return nil, nil, fmt.Errorf("conflicting fullUrl")
				}
				refs[alias] = key
			}
		}
		if r.Meta.VersionID == "" {
			r.Meta.VersionID = "1"
		}
		if !validID.MatchString(r.Meta.VersionID) {
			return nil, nil, fmt.Errorf("invalid version")
		}
		version := key + "@" + r.Meta.VersionID
		var raw obj
		json.Unmarshal(entry.Resource, &raw)
		if old, ok := seen[version]; ok {
			if old != encode(raw) {
				return nil, nil, fmt.Errorf("conflicting duplicate %s", version)
			}
			continue
		}
		seen[version] = encode(raw)
		switch r.ResourceType {
		case "Patient", "Encounter":
			if owners[r.ResourceType].ID != "" {
				return nil, nil, fmt.Errorf("multiple %s resources", r.ResourceType)
			}
			allowed := false
			for _, i := range r.Identifier {
				if i.System == "urn:vitalfork:synthetic" && i.Value == strings.ToLower(r.ResourceType)+"-"+ids[0] {
					allowed = true
				}
			}
			if !allowed {
				return nil, nil, fmt.Errorf("missing allowlisted synthetic %s identifier", r.ResourceType)
			}
			owners[r.ResourceType] = r
		case "Observation":
			observations = append(observations, r)
		default:
			return nil, nil, fmt.Errorf("unexpected resource %s", r.ResourceType)
		}
	}
	p, e := owners["Patient"], owners["Encounter"]
	if p.ID == "" || e.ID == "" || refs[e.Subject.Reference] != "Patient/"+p.ID {
		return nil, nil, fmt.Errorf("missing or mismatched Patient/Encounter")
	}
	mapping := map[string]string{"Patient": p.ID, "Encounter": e.ID}
	var events []Event
	for _, r := range observations {
		if refs[r.Subject.Reference] != "Patient/"+p.ID || refs[r.Encounter.Reference] != "Encounter/"+e.ID {
			return nil, nil, fmt.Errorf("%s: mismatched subject or encounter", r.ID)
		}
		if r.Status != "final" && r.Status != "corrected" && r.Status != "amended" {
			return nil, nil, fmt.Errorf("%s: unsupported status", r.ID)
		}
		m, err := minute(r.EffectiveDateTime)
		if err != nil {
			return nil, nil, fmt.Errorf("%s effectiveDateTime: %w", r.ID, err)
		}
		t, err := minute(r.Issued)
		if err != nil || t < m {
			return nil, nil, fmt.Errorf("%s: require issued at or after measurement", r.ID)
		}
		j := -1
		for _, coding := range r.Code.Coding {
			if coding.System == "http://loinc.org" {
				j = slices.Index(codes, coding.Code)
			}
		}
		q := r.ValueQuantity
		if j < 0 || q.Value == nil || *q.Value != tenth(*q.Value) || q.Unit != units[j] || q.Code != "" && q.Code != units[j] || q.System != "" && q.System != "http://unitsofmeasure.org" {
			return nil, nil, fmt.Errorf("%s: check LOINC, value and UCUM unit", r.ID)
		}
		events = append(events, Event{r.ID, r.Meta.VersionID, signals[j], codes[j], units[j], *q.Value, m, t})
	}
	return prefix(events, 720), mapping, nil
}

// Only the known manifest may cross the import boundary. Preserve source IDs separately.
func importCase(data []byte, source string) (Case, error) {
	events, m, err := parseBundle(data)
	if err != nil {
		return Case{}, err
	}
	c := scenario(0)
	if len(events) != len(c.Events) {
		return Case{}, fmt.Errorf("expected exactly %d synthetic observations", len(c.Events))
	}
	for i, x := range c.Events {
		k := slices.IndexFunc(events, func(y Event) bool {
			return x.Signal == y.Signal && x.Value == y.Value && x.Measured == y.Measured && x.Released == y.Released
		})
		if k < 0 {
			return Case{}, fmt.Errorf("fixture mismatch at %s", x.ID)
		}
		m[x.ID] = events[k].ID
		c.Events[i].Version = events[k].Version
		events = slices.Delete(events, k, k+1)
	}
	c.Mapping = m
	c.Source = source
	c.Snapshot = hash(c)[:16]
	return c, nil
}
