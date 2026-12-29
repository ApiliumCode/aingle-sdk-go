package history

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const term = "urn:aingle:decision:v1:"

var (
	iriPattern      = regexp.MustCompile(`^(https?://|urn:)[^<>"{}|\\^\x00-\x20]+$`)
	accountPattern  = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,80}$`)
	producerPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,96}$`)
)

func validIRI(v string) bool {
	return utf8.ValidString(v) && utf8.RuneCountInString(v) <= 1024 && iriPattern.MatchString(v)
}

// Actor is the linked Studio identity that recorded a row.
type Actor struct {
	Account string `json:"account"`
	Key     string `json:"key"`
}

// Row is a public projection of one fact. Object is either a string literal
// or a map[string]any with a single "node" string. VerifiedProducer is set
// when Studio checked the event against a pinned producer key.
type Row struct {
	Subject          string `json:"subject"`
	Predicate        string `json:"predicate"`
	Object           any    `json:"object"`
	ID               string `json:"id"`
	Origin           string `json:"origin"`
	Actor            *Actor `json:"actor"`
	Depth            int    `json:"depth"`
	VerifiedProducer string `json:"verifiedProducer,omitempty"`
}

// Node returns the referenced IRI, or an empty string for a literal.
func (r Row) Node() string {
	obj, _ := r.Object.(map[string]any)
	name, _ := obj["node"].(string)
	return name
}

// Record describes a projected event. A legacy record can have kind "unknown".
type Record struct {
	Subject string `json:"subject"`
	Kind    string `json:"kind"`
	Depth   int    `json:"depth"`
}

// Decision is a reachable decision, action or outcome and the ordered row IDs
// that connect the requested root to it.
type Decision struct {
	Record
	Path []string `json:"path"`
}

// Projection contains the common fields of both read operations.
// Inspect Missing and Truncated before interpreting an empty result.
type Projection struct {
	Native    bool     `json:"native"`
	Signer    string   `json:"signer"`
	Base      string   `json:"base"`
	Target    string   `json:"target"`
	Subject   string   `json:"subject"`
	Rows      []Row    `json:"rows"`
	Missing   []string `json:"missing"`
	Truncated bool     `json:"truncated"`
}

// Memory contains the public records associated with the requested subject.
type Memory struct {
	Projection
	Records []Record `json:"records"`
}

// Impact contains the decisions reached from the requested evidence.
type Impact struct {
	Projection
	Decisions []Decision `json:"decisions"`
}

func (o Options) limit() int {
	if o.Limit == 0 {
		return 32
	}
	return o.Limit
}

func (p Projection) checkedRows(signer, subject string, o Options, maxDepth int) map[string]Row {
	if !p.Native || p.Signer != signer || p.Base != o.Base || p.Target != o.Target || p.Subject != subject || len(p.Missing) > o.limit()+1 {
		return nil
	}
	for _, missing := range p.Missing {
		if !validIRI(missing) {
			return nil
		}
	}
	rows := make(map[string]Row, len(p.Rows))
	perSubject := make(map[string]int)
	for _, r := range p.Rows {
		if !validIRI(r.Subject) || !hashPattern.MatchString(r.ID) || !hashPattern.MatchString(r.Origin) || r.Depth < 0 || r.Depth > maxDepth || (r.Depth == 0) != (r.Subject == subject) {
			return nil
		}
		if _, ok := rows[r.ID]; ok {
			return nil
		}
		perSubject[r.Subject]++
		if perSubject[r.Subject] > 64 || len(perSubject) > o.limit()+1 {
			return nil
		}
		if r.Actor != nil && (!accountPattern.MatchString(r.Actor.Account) || !hashPattern.MatchString(r.Actor.Key)) {
			return nil
		}
		if r.VerifiedProducer != "" && (!producerPattern.MatchString(r.VerifiedProducer) || !strings.HasPrefix(r.Subject, "urn:aingle:event:v1:"+r.VerifiedProducer+":")) {
			return nil
		}
		switch r.Predicate {
		case term + "agent", term + "dependsOn", term + "supersedes":
			if !validIRI(r.Node()) {
				return nil
			}
		case term + "kind", term + "summary", term + "occurredAt", term + "digest":
			v, ok := r.Object.(string)
			if !ok || strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > 2048 || strings.ContainsRune(v, 0) {
				return nil
			}
		default:
			return nil
		}
		rows[r.ID] = r
	}
	return rows
}

func (m Memory) valid(signer, subject string, o Options) bool {
	if len(m.Records) > o.limit() {
		return false
	}
	rows := m.checkedRows(signer, subject, o, 1)
	if rows == nil {
		return false
	}
	records := make(map[string]int)
	for _, r := range m.Records {
		if !validIRI(r.Subject) || r.Depth < 0 || r.Depth > 1 || (r.Depth == 0) != (r.Subject == subject) {
			return false
		}
		if _, exists := records[r.Subject]; exists {
			return false
		}
		switch r.Kind {
		case "memory", "fact", "decision", "action", "outcome", "correction", "unknown":
		default:
			return false
		}
		records[r.Subject] = r.Depth
	}
	for _, r := range rows {
		if depth, ok := records[r.Subject]; !ok || depth != r.Depth {
			return false
		}
	}
	return true
}

func (i Impact) valid(signer, subject string, o Options) bool {
	if len(i.Decisions) > o.limit() {
		return false
	}
	depth := o.Depth
	if depth == 0 {
		depth = 4
	}
	rows := i.checkedRows(signer, subject, o, depth)
	if rows == nil {
		return false
	}
	decisions := make(map[string]bool)
	for _, r := range i.Decisions {
		if decisions[r.Subject] || r.Depth < 1 || r.Depth > depth || len(r.Path) != r.Depth {
			return false
		}
		if r.Kind != "decision" && r.Kind != "action" && r.Kind != "outcome" {
			return false
		}
		decisions[r.Subject] = true
		node := subject
		seen := map[string]bool{node: true}
		for pos, id := range r.Path {
			edge, ok := rows[id]
			if !ok || edge.Predicate != term+"dependsOn" || edge.Node() != node || edge.Depth != pos+1 || seen[edge.Subject] {
				return false
			}
			node = edge.Subject
			seen[node] = true
		}
		if node != r.Subject {
			return false
		}
	}
	return true
}
