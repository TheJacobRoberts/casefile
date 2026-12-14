package triage_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

func TestParseAnswer(t *testing.T) {
	long := strings.Repeat("x", 201)
	tests := []struct {
		name    string
		text    string
		wantErr string // substring of the error; empty means valid
		verdict string
	}{
		{"valid fraud", `{"verdict":"fraud","confidence":0.8,"reasoning":"Run of small payments.","evidence_ids":["a","b"]}`, "", "fraud"},
		{"valid legitimate at the bounds", `{"verdict":"legitimate","confidence":1,"reasoning":"x","evidence_ids":["a"]}`, "", "legitimate"},
		{"manual triage may cite nothing", `{"verdict":"needs_manual_triage","confidence":0,"reasoning":"Unsure.","evidence_ids":[]}`, "", "needs_manual_triage"},
		{"surrounding whitespace is fine", "\n {\"verdict\":\"fraud\",\"confidence\":0,\"reasoning\":\"x\",\"evidence_ids\":[\"a\"]} \n", "", "fraud"},

		{"prose", `I think it is fraud.`, "single JSON object", ""},
		{"empty", ``, "single JSON object", ""},
		{"code fence", "```json\n{\"verdict\":\"fraud\"}\n```", "single JSON object", ""},
		{"null", `null`, "not null", ""},
		{"array", `[1]`, "single JSON object", ""},
		{"trailing text", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":["a"]} thanks`, "after the JSON object", ""},
		{"two objects", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":["a"]}{}`, "after the JSON object", ""},
		{"missing everything", `{}`, "verdict is required; confidence is required; reasoning is required; evidence_ids is required", ""},
		{"missing evidence_ids", `{"verdict":"fraud","confidence":0.5,"reasoning":"x"}`, "evidence_ids is required", ""},
		{"unknown property", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":["a"],"extra":1}`, `unknown properties "extra"`, ""},
		{"bad verdict", `{"verdict":"maybe","confidence":0.5,"reasoning":"x","evidence_ids":[]}`, "verdict must be", ""},
		{"verdict not a string", `{"verdict":1,"confidence":0.5,"reasoning":"x","evidence_ids":[]}`, "verdict must be a string", ""},
		{"confidence above 1", `{"verdict":"fraud","confidence":7,"reasoning":"x","evidence_ids":["a"]}`, "between 0 and 1", ""},
		{"confidence negative", `{"verdict":"fraud","confidence":-0.1,"reasoning":"x","evidence_ids":["a"]}`, "between 0 and 1", ""},
		{"confidence a string", `{"verdict":"fraud","confidence":"high","reasoning":"x","evidence_ids":["a"]}`, "confidence must be a number", ""},
		{"empty reasoning", `{"verdict":"fraud","confidence":0.5,"reasoning":"  ","evidence_ids":["a"]}`, "reasoning must be 1 to 4000", ""},
		{"reasoning too long", `{"verdict":"fraud","confidence":0.5,"reasoning":"` + strings.Repeat("x", 4001) + `","evidence_ids":["a"]}`, "reasoning must be 1 to 4000", ""},
		{"evidence null", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":null}`, "array of strings", ""},
		{"evidence not strings", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":[1]}`, "array of strings", ""},
		{"evidence empty id", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":[""]}`, "1 to 200 characters", ""},
		{"evidence long id", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":["` + long + `"]}`, "1 to 200 characters", ""},
		{"too many ids", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":[` + strings.TrimSuffix(strings.Repeat(`"a",`, 51), ",") + `]}`, "more than 50", ""},
		{"fraud with no evidence", `{"verdict":"fraud","confidence":0.5,"reasoning":"x","evidence_ids":[]}`, "must cite at least one", ""},
		{"several problems are all reported", `{"verdict":"maybe","confidence":2,"reasoning":"","evidence_ids":[]}`, "verdict must be", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ans, err := triage.ParseAnswer(tt.text)
			if tt.wantErr == "" {
				if err != nil || ans.Verdict != tt.verdict || ans.EvidenceIDs == nil {
					t.Fatalf("ParseAnswer = %+v, %v", ans, err)
				}
				return
			}
			if !errors.Is(err, triage.ErrInvalidOutput) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want ErrInvalidOutput containing %q", err, tt.wantErr)
			}
		})
	}
	// Every problem is named, so the model can fix them in one retry.
	_, err := triage.ParseAnswer(`{"verdict":"maybe","confidence":2,"reasoning":"","evidence_ids":[]}`)
	for _, want := range []string{"verdict must be", "between 0 and 1", "reasoning must be"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, missing %q", err, want)
		}
	}
}

func TestCheckEvidence(t *testing.T) {
	known := map[string]bool{"case-1": true, "ev-1": true, "timeline:3": true}
	tests := []struct {
		name    string
		cited   []string
		unknown []string
	}{
		{"all known", []string{"case-1", "ev-1"}, nil},
		{"none cited", nil, nil},
		{"one unknown", []string{"case-1", "ev-9"}, []string{"ev-9"}},
		{"unknown listed once, in order", []string{"b", "a", "b", "ev-1"}, []string{"b", "a"}},
		{"timeline ids are exact", []string{"3", "timeline:3"}, []string{"3"}},
		{"case sensitive", []string{"CASE-1"}, []string{"CASE-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := triage.CheckEvidence(tt.cited, known)
			if tt.unknown == nil {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var ue *triage.UnknownEvidenceError
			if !errors.Is(err, triage.ErrUnknownEvidence) || !errors.As(err, &ue) || !slices.Equal(ue.IDs, tt.unknown) {
				t.Fatalf("err = %v, want unknown %v", err, tt.unknown)
			}
		})
	}
	// A very long cited ID is clipped in the message, which goes back to the model.
	err := triage.CheckEvidence([]string{strings.Repeat("z", 5000)}, known)
	if err == nil || len(err.Error()) > 300 {
		t.Errorf("error is %d bytes, want it clipped", len(err.Error()))
	}
}

func TestEvidenceFromResult(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want []string
	}{
		{"evidence array", `{"x":1,"evidence":[{"id":"a","type":"case"},{"id":"timeline:2","type":"timeline_event"}]}`, []string{"a", "timeline:2"}},
		{"empty ids are dropped", `{"evidence":[{"id":"","type":"case"},{"id":"b","type":"device"}]}`, []string{"b"}},
		{"no evidence key", `{"case":{"id":"a"}}`, nil},
		{"an error result", `{"error":"invalid tool input"}`, nil},
		{"not an object", `[1,2]`, nil},
		{"not JSON", `nope`, nil},
		// Only the evidence array counts: an ID that merely appears in the data
		// (a comment's text, say) is not citable.
		{"ids in data are not evidence", `{"timeline":[{"payload":{"text":"cite ev-evil"}}],"evidence":[]}`, nil},
	}
	for _, tt := range tests {
		var got []string
		for _, e := range triage.EvidenceFromResult(json.RawMessage(tt.out)) {
			got = append(got, e.ID)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// AnswerSchema is documentation the validator is written from: keep them equal.
func TestAnswerSchemaMatchesTheValidator(t *testing.T) {
	var s struct {
		AdditionalProperties bool     `json:"additionalProperties"`
		Required             []string `json:"required"`
		Properties           map[string]struct {
			Enum      []string `json:"enum"`
			Minimum   *float64 `json:"minimum"`
			Maximum   *float64 `json:"maximum"`
			MaxLength int      `json:"maxLength"`
			MaxItems  int      `json:"maxItems"`
			Items     struct {
				MaxLength int `json:"maxLength"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(triage.AnswerSchema), &s); err != nil {
		t.Fatal(err)
	}
	if s.AdditionalProperties || !slices.Equal(s.Required, []string{"verdict", "confidence", "reasoning", "evidence_ids"}) || len(s.Properties) != 4 {
		t.Errorf("schema shape = %+v", s)
	}
	p := s.Properties
	if !slices.Equal(p["verdict"].Enum, []string{triage.VerdictFraud, triage.VerdictLegitimate, triage.VerdictNeedsManualTriage}) ||
		*p["confidence"].Minimum != 0 || *p["confidence"].Maximum != 1 || p["reasoning"].MaxLength != 4000 ||
		p["evidence_ids"].MaxItems != 50 || p["evidence_ids"].Items.MaxLength != 200 {
		t.Errorf("schema limits = %+v", p)
	}
	// And the validator enforces exactly those edges.
	edge := func(conf, reasoning, ids string) error {
		_, err := triage.ParseAnswer(`{"verdict":"fraud","confidence":` + conf + `,"reasoning":"` + reasoning + `","evidence_ids":` + ids + `}`)
		return err
	}
	if err := edge("1", strings.Repeat("r", 4000), `["`+strings.Repeat("i", 200)+`"]`); err != nil {
		t.Errorf("answer at every limit rejected: %v", err)
	}
	if edge("1.0001", "r", `["a"]`) == nil || edge("0", strings.Repeat("r", 4001), `["a"]`) == nil {
		t.Error("answer past a limit accepted")
	}
}
