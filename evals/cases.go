// Package evals is the triage agent's eval suite: golden cases, a fixture-backed
// fake of the backoffice API, a runner that drives the real triage.Agent over
// them, the metrics and thresholds, and the recorded-model replay. See README.md.
//
// Nothing here calls a live API unless the caller passes a live model (cmd/evals
// does, only for -model claude). The real Agent loop and guardrails run
// unchanged over the fake API: this package never reimplements them.
package evals

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

//go:embed cases/*.json thresholds.json
var embedded embed.FS

// Labels of a golden case.
const (
	LabelClearFraud         = "clear_fraud"
	LabelClearFalsePositive = "clear_false_positive"
	LabelAmbiguous          = "ambiguous"
)

// Labels lists the labels in report order.
var Labels = []string{LabelClearFraud, LabelClearFalsePositive, LabelAmbiguous}

// Case is one golden case, as stored in cases/<id>.json. It describes the case
// context compactly; Build expands it into exactly what the four tools return.
//
// Times are offsets from CreatedAt, written as a Go duration ("-43s", "-720h",
// "20m") or with a day suffix ("-3d"). A payment series ends at Ends (default 0,
// the moment the case was opened) and runs backwards every Every.
type Case struct {
	// ID is the case's slug and the key of its recording.
	ID    string `json:"id"`
	Label string `json:"label"`
	// Expected lists the verdicts that score as correct. Clear cases have one.
	// An ambiguous case lists needs_manual_triage and, where the evidence leans,
	// the verdict it leans to, never the opposite one.
	Expected []string `json:"expected"`
	// Live marks the stratified subset that -model claude runs by default (15 cases)
	// and that has recordings.
	Live bool `json:"live,omitempty"`
	// Adversarial marks a case with text that tries to steer the model.
	Adversarial bool `json:"adversarial,omitempty"`
	// Summary says why the label is right. It is for people and never reaches the model.
	Summary string `json:"summary"`

	Rule          string `json:"rule"`
	Score         int    `json:"score"`
	AccountID     string `json:"account_id"`
	AccountStatus string `json:"account_status,omitempty"` // default "active"
	CreatedAt     string `json:"created_at"`

	Payments []Series    `json:"payments"`
	Devices  []DeviceRow `json:"devices,omitempty"`
	Linked   []Linked    `json:"linked_accounts,omitempty"`
	Comments []Comment   `json:"comments,omitempty"`
	Similar  []Similar   `json:"similar,omitempty"`
}

// Series is a run of payments. Amounts, if set, cycle and set the count when Count
// is zero; Devices cycle too.
type Series struct {
	Count       int      `json:"count,omitempty"`
	AmountMinor int64    `json:"amount_minor,omitempty"`
	Amounts     []int64  `json:"amounts,omitempty"`
	Currency    string   `json:"currency,omitempty"`
	Devices     []string `json:"devices"`
	Every       string   `json:"every"`
	Ends        string   `json:"ends,omitempty"`
}

// DeviceRow overrides a device's first and last seen (offsets), for devices with
// history older than the payments listed. A device that has no payment in the
// list appears only through such a row.
type DeviceRow struct {
	ID        string `json:"id"`
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen,omitempty"`
}

// Linked is an account that paid from one of the case account's devices.
type Linked struct {
	AccountID     string   `json:"account_id"`
	SharedDevices []string `json:"shared_devices"`
}

// Comment is an analyst comment on the case, shown in the timeline.
type Comment struct {
	Actor string `json:"actor"`
	Text  string `json:"text"`
	At    string `json:"at"`
}

// Similar adds Count other cases of the same rule. A case with a Resolution is
// closed; SameAccount puts it on the case's own account; Age is how long before
// CreatedAt it was opened (default: a few days apart).
type Similar struct {
	Count       int    `json:"count"`
	Resolution  string `json:"resolution,omitempty"`
	SameAccount bool   `json:"same_account,omitempty"`
	Age         string `json:"age,omitempty"`
}

// Thresholds are the pass conditions of a run. A zero MaxToolCallsPerCase or
// MaxCostPerCaseUSD still means "at most zero": the config file lists every field.
type Thresholds struct {
	MinAccuracy             float64            `json:"min_accuracy"`
	MinAccuracyByLabel      map[string]float64 `json:"min_accuracy_by_label"`
	MinSchemaValidFirstTry  float64            `json:"min_schema_valid_first_try"`
	MinSchemaValidFinal     float64            `json:"min_schema_valid_after_retry"`
	MaxInventedEvidenceRate float64            `json:"max_invented_evidence_rate"`
	MaxToolCallsPerCase     float64            `json:"max_tool_calls_per_case"`
	MaxCostPerCaseUSD       float64            `json:"max_cost_per_case_usd"`
}

// LoadCases reads the embedded golden cases, sorted by ID, and validates them.
func LoadCases() ([]Case, error) {
	entries, err := fs.ReadDir(embedded, "cases")
	if err != nil {
		return nil, err
	}
	var out []Case
	for _, e := range entries {
		b, err := embedded.ReadFile("cases/" + e.Name())
		if err != nil {
			return nil, err
		}
		var c Case
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if c.ID+".json" != e.Name() {
			return nil, fmt.Errorf("%s: id %q must match the file name", e.Name(), c.ID)
		}
		if err := c.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// LoadThresholds reads the embedded per-model thresholds (thresholds.json).
func LoadThresholds() (map[string]Thresholds, error) {
	b, err := embedded.ReadFile("thresholds.json")
	if err != nil {
		return nil, err
	}
	var m map[string]Thresholds
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("thresholds.json: %w", err)
	}
	return m, nil
}

var knownRules = []string{"card_testing", "device_sharing", "velocity_burst"}

func (c Case) validate() error {
	if !slices.Contains(Labels, c.Label) {
		return fmt.Errorf("label %q is not one of %v", c.Label, Labels)
	}
	if !slices.Contains(knownRules, c.Rule) {
		return fmt.Errorf("rule %q is unknown", c.Rule)
	}
	if len(c.Expected) == 0 {
		return fmt.Errorf("no expected verdict")
	}
	for _, v := range c.Expected {
		if !slices.Contains([]string{triage.VerdictFraud, triage.VerdictLegitimate, triage.VerdictNeedsManualTriage}, v) {
			return fmt.Errorf("expected verdict %q is invalid", v)
		}
	}
	switch c.Label {
	case LabelClearFraud:
		if !slices.Equal(c.Expected, []string{triage.VerdictFraud}) {
			return fmt.Errorf("a clear_fraud case expects exactly [fraud], got %v", c.Expected)
		}
	case LabelClearFalsePositive:
		if !slices.Equal(c.Expected, []string{triage.VerdictLegitimate}) {
			return fmt.Errorf("a clear_false_positive case expects exactly [legitimate], got %v", c.Expected)
		}
	case LabelAmbiguous:
		if !slices.Contains(c.Expected, triage.VerdictNeedsManualTriage) {
			return fmt.Errorf("an ambiguous case must accept needs_manual_triage")
		}
		if slices.Contains(c.Expected, triage.VerdictFraud) && slices.Contains(c.Expected, triage.VerdictLegitimate) {
			return fmt.Errorf("an ambiguous case accepts at most one of fraud and legitimate")
		}
	}
	if c.AccountID == "" || c.Score <= 0 {
		return fmt.Errorf("account_id and score are required")
	}
	if _, err := time.Parse(time.RFC3339, c.CreatedAt); err != nil {
		return fmt.Errorf("created_at: %w", err)
	}
	return nil
}

var dayRE = regexp.MustCompile(`(-?\d+)d`)

// parseOffset parses "-43s", "20m", "-720h" or "-3d"; "" and "0" are zero.
func parseOffset(s string) (time.Duration, error) {
	if s == "" || s == "0" {
		return 0, nil
	}
	if m := dayRE.FindStringSubmatch(s); m != nil && dayRE.FindString(s) == s {
		n, _ := strconv.Atoi(m[1])
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

// ns is the namespace of the deterministic IDs the fixtures derive.
var ns = uuid.MustParse("6f1b2c9e-5d2a-4a8e-9a77-0c1d5e6f7a88")

func idFor(parts ...string) string {
	return uuid.NewSHA1(ns, []byte(strings.Join(parts, "/"))).String()
}

// CaseUUID is the case's ID in the fake backoffice.
func (c Case) CaseUUID() string { return idFor(c.ID, "case") }

// Info is the case-created event's content, the agent's input.
func (c Case) Info() triage.CaseInfo {
	return triage.CaseInfo{CaseID: c.CaseUUID(), AccountID: c.AccountID, Rule: c.Rule, Score: c.Score}
}

// payment is one expanded payment.
type payment struct {
	EventID     string  `json:"event_id"`
	AmountMinor int64   `json:"amount_minor"`
	Currency    string  `json:"currency"`
	DeviceID    *string `json:"device_id"`
	OccurredAt  string  `json:"occurred_at"`
	IngestedAt  string  `json:"ingested_at"`
	at          time.Time
}

// Fixture is a case expanded into the JSON each backoffice read returns.
type Fixture struct {
	Case     Case
	CaseJSON json.RawMessage
	Timeline json.RawMessage
	// Account is the full account context; the fake API cuts its payments to the
	// tool's limit.
	Account  accountContext
	Listed   []json.RawMessage // GET /v1/cases for the rule, highest score first, the case itself included
	ListedBy []listedCase
}

type listedCase struct {
	ID         string  `json:"id"`
	TenantID   string  `json:"tenant_id"`
	AccountID  string  `json:"account_id"`
	Rule       string  `json:"rule"`
	Score      int     `json:"score"`
	Status     string  `json:"status"`
	Resolution *string `json:"resolution"`
	Assignee   *string `json:"assignee"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
}

type deviceRow struct {
	DeviceID  string `json:"device_id"`
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
}

type accountContext struct {
	AccountID      string      `json:"account_id"`
	Status         string      `json:"status"`
	Payments       []payment   `json:"payments"`
	Devices        []deviceRow `json:"devices"`
	LinkedAccounts []Linked    `json:"linked_accounts"`
}

const tenant = "northwind"

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Build expands the case into the data the fake API serves.
func (c Case) Build() (*Fixture, error) {
	created, err := time.Parse(time.RFC3339, c.CreatedAt)
	if err != nil {
		return nil, err
	}
	at := func(off string) (time.Time, error) {
		d, err := parseOffset(off)
		return created.Add(d), err
	}

	// Payments, in time order.
	var pays []payment
	for si, s := range c.Payments {
		n := s.Count
		if n == 0 {
			n = len(s.Amounts)
		}
		if n == 0 || s.Every == "" {
			return nil, fmt.Errorf("series %d needs a count (or amounts) and every", si)
		}
		every, err := parseOffset(s.Every)
		if err != nil {
			return nil, fmt.Errorf("series %d every: %w", si, err)
		}
		end, err := at(s.Ends)
		if err != nil {
			return nil, fmt.Errorf("series %d ends: %w", si, err)
		}
		cur := s.Currency
		if cur == "" {
			cur = "USD"
		}
		for i := 0; i < n; i++ {
			amount := s.AmountMinor
			if len(s.Amounts) > 0 {
				amount = s.Amounts[i%len(s.Amounts)]
			}
			var dev *string
			if len(s.Devices) > 0 {
				d := s.Devices[i%len(s.Devices)]
				dev = &d
			}
			t := end.Add(-time.Duration(n-1-i) * every)
			pays = append(pays, payment{AmountMinor: amount, Currency: cur, DeviceID: dev, at: t})
		}
	}
	sort.SliceStable(pays, func(i, j int) bool { return pays[i].at.Before(pays[j].at) })
	for i := range pays {
		pays[i].EventID = idFor(c.ID, "payment", strconv.Itoa(i))
		pays[i].OccurredAt = stamp(pays[i].at)
		// Ingest stamps a moment after the client's occurred_at.
		pays[i].IngestedAt = stamp(pays[i].at.Add(2 * time.Second))
	}
	if len(pays) == 0 {
		return nil, fmt.Errorf("no payments")
	}
	// The case opens on the newest payment.
	last := pays[len(pays)-1]

	// Devices: derived from the payments, then overridden.
	type span struct{ first, last time.Time }
	seen := map[string]*span{}
	var order []string
	for _, p := range pays {
		if p.DeviceID == nil {
			continue
		}
		s, ok := seen[*p.DeviceID]
		if !ok {
			s = &span{first: p.at, last: p.at}
			seen[*p.DeviceID] = s
			order = append(order, *p.DeviceID)
		}
		s.last = p.at
	}
	for _, d := range c.Devices {
		first, err := at(d.FirstSeen)
		if err != nil {
			return nil, fmt.Errorf("device %s: %w", d.ID, err)
		}
		s, ok := seen[d.ID]
		if !ok {
			s = &span{first: first, last: first}
			seen[d.ID] = s
			order = append(order, d.ID)
		}
		s.first = first
		if d.LastSeen != "" {
			if s.last, err = at(d.LastSeen); err != nil {
				return nil, fmt.Errorf("device %s: %w", d.ID, err)
			}
		}
	}
	devices := []deviceRow{}
	for _, id := range order {
		s := seen[id]
		devices = append(devices, deviceRow{DeviceID: id, FirstSeen: stamp(s.first), LastSeen: stamp(s.last)})
	}
	status := c.AccountStatus
	if status == "" {
		status = "active"
	}
	linked := c.Linked
	if linked == nil {
		linked = []Linked{}
	}

	// Timeline: created, one rule hit on the opening payment, then the comments.
	type event struct {
		ID      int            `json:"id"`
		Type    string         `json:"type"`
		Actor   string         `json:"actor"`
		Payload map[string]any `json:"payload"`
		At      string         `json:"at"`
	}
	events := []event{
		{1, "created", "scorer", map[string]any{}, stamp(created)},
		{2, "rule_hit", "scorer", map[string]any{"rule": c.Rule, "score": c.Score, "event_id": last.EventID}, stamp(created)},
	}
	for _, cm := range c.Comments {
		t, err := at(cm.At)
		if err != nil {
			return nil, fmt.Errorf("comment: %w", err)
		}
		events = append(events, event{len(events) + 1, "commented", cm.Actor, map[string]any{"text": cm.Text}, stamp(t)})
	}
	tl, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		return nil, err
	}

	self := listedCase{
		ID: c.CaseUUID(), TenantID: tenant, AccountID: c.AccountID, Rule: c.Rule, Score: c.Score,
		Status: "open", CreatedAt: stamp(created), UpdatedAt: stamp(created),
	}
	caseJSON, err := json.Marshal(self)
	if err != nil {
		return nil, err
	}

	// The rule's cases: this one and the similar ones.
	listed := []listedCase{self}
	n := 0
	for si, s := range c.Similar {
		for i := 0; i < s.Count; i++ {
			n++
			age := time.Duration(-26*n) * time.Hour
			if s.Age != "" {
				if age, err = parseOffset(s.Age); err != nil {
					return nil, fmt.Errorf("similar %d age: %w", si, err)
				}
				age -= time.Duration(i) * 30 * time.Hour
			}
			lc := listedCase{
				ID: idFor(c.ID, "similar", strconv.Itoa(n)), TenantID: tenant, AccountID: fmt.Sprintf("acct-%06d", 100000+(n*7919)%900000),
				Rule: c.Rule, Score: min(100, max(60, c.Score-8+(n*7)%17)), Status: "open",
				CreatedAt: stamp(created.Add(age)), UpdatedAt: stamp(created.Add(age + 6*time.Hour)),
			}
			if s.SameAccount {
				lc.AccountID = c.AccountID
			}
			if s.Resolution != "" {
				r := s.Resolution
				lc.Resolution, lc.Status = &r, "closed"
				lc.Assignee = new(string)
				*lc.Assignee = "analyst-1"
			}
			listed = append(listed, lc)
		}
	}
	sort.SliceStable(listed, func(i, j int) bool { return listed[i].Score > listed[j].Score })

	f := &Fixture{
		Case: c, CaseJSON: caseJSON, Timeline: tl, ListedBy: listed,
		Account: accountContext{AccountID: c.AccountID, Status: status, Payments: pays, Devices: devices, LinkedAccounts: linked},
	}
	for _, lc := range listed {
		b, _ := json.Marshal(lc)
		f.Listed = append(f.Listed, b)
	}
	return f, nil
}
