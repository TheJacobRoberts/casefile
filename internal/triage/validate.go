package triage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

// Limits on a recommendation, the same ones the backoffice enforces when it
// stores one (internal/casework), so an answer that passes here is storable.
const (
	maxReasoningLength  = 4000
	maxEvidenceIDs      = 50
	maxEvidenceIDLength = 200
)

// AnswerSchema is the JSON Schema of the model's final answer. It is what a
// model adapter can hand to a provider's structured-output feature and what the
// evals document; ParseAnswer is its hand-written, dependency-free validator
// (TestAnswerSchemaMatchesTheValidator keeps the two in step). Beyond the
// schema, a "fraud" or "legitimate" verdict must cite at least one evidence ID:
// advice with nothing behind it is not advice.
const AnswerSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "Triage recommendation",
  "type": "object",
  "additionalProperties": false,
  "required": ["verdict", "confidence", "reasoning", "evidence_ids"],
  "properties": {
    "verdict": {"enum": ["fraud", "legitimate", "needs_manual_triage"]},
    "confidence": {"type": "number", "minimum": 0, "maximum": 1},
    "reasoning": {"type": "string", "minLength": 1, "maxLength": 4000},
    "evidence_ids": {
      "type": "array",
      "maxItems": 50,
      "items": {"type": "string", "minLength": 1, "maxLength": 200}
    }
  }
}`

// Answer is the model's final answer once it passed the schema.
type Answer struct {
	Verdict     string   `json:"verdict"`
	Confidence  float64  `json:"confidence"`
	Reasoning   string   `json:"reasoning"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// Errors from the validators; test with errors.Is.
var (
	// ErrInvalidOutput: the answer does not match AnswerSchema. The error's text
	// lists every problem found.
	ErrInvalidOutput = errors.New("answer does not match the schema")
	// ErrUnknownEvidence: the answer cites an ID that no tool result of the run
	// contains.
	ErrUnknownEvidence = errors.New("answer cites evidence that no tool returned")
)

// UnknownEvidenceError lists the cited IDs that are not in the tool results.
type UnknownEvidenceError struct{ IDs []string }

func (e *UnknownEvidenceError) Error() string {
	shown := make([]string, 0, len(e.IDs))
	for _, id := range e.IDs[:min(len(e.IDs), 10)] {
		shown = append(shown, fmt.Sprintf("%q", clipText(id, 80)))
	}
	more := ""
	if len(e.IDs) > 10 {
		more = fmt.Sprintf(" and %d more", len(e.IDs)-10)
	}
	return ErrUnknownEvidence.Error() + ": " + strings.Join(shown, ", ") + more
}

// Is makes errors.Is(err, ErrUnknownEvidence) true.
func (e *UnknownEvidenceError) Is(target error) bool { return target == ErrUnknownEvidence }

func clipText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}

// ParseAnswer validates text against AnswerSchema and returns the answer. The
// text must be one JSON object and nothing else (no prose, no code fence). On
// failure the error wraps ErrInvalidOutput and names every problem, so it can be
// fed back to the model as is. It is pure.
func ParseAnswer(text string) (Answer, error) {
	fail := func(problems ...string) (Answer, error) {
		return Answer{}, fmt.Errorf("%w: %s", ErrInvalidOutput, strings.Join(problems, "; "))
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return fail("the answer must be a single JSON object and nothing else (" + clipText(err.Error(), 100) + ")")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fail("the answer has text after the JSON object")
	}
	if raw == nil {
		return fail("the answer must be a JSON object, not null")
	}

	var problems []string
	known := map[string]bool{"verdict": true, "confidence": true, "reasoning": true, "evidence_ids": true}
	var extra []string
	for k := range raw {
		if !known[k] {
			extra = append(extra, fmt.Sprintf("%q", clipText(k, 40)))
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		problems = append(problems, "unknown properties "+strings.Join(extra, ", "))
	}
	for _, k := range []string{"verdict", "confidence", "reasoning", "evidence_ids"} {
		if _, ok := raw[k]; !ok {
			problems = append(problems, k+" is required")
		}
	}

	var ans Answer
	if v, ok := raw["verdict"]; ok {
		if json.Unmarshal(v, &ans.Verdict) != nil {
			problems = append(problems, "verdict must be a string")
		} else if ans.Verdict != VerdictFraud && ans.Verdict != VerdictLegitimate && ans.Verdict != VerdictNeedsManualTriage {
			problems = append(problems, `verdict must be "fraud", "legitimate" or "needs_manual_triage"`)
		}
	}
	if v, ok := raw["confidence"]; ok {
		if json.Unmarshal(v, &ans.Confidence) != nil {
			problems = append(problems, "confidence must be a number")
		} else if math.IsNaN(ans.Confidence) || ans.Confidence < 0 || ans.Confidence > 1 {
			problems = append(problems, "confidence must be between 0 and 1")
		}
	}
	if v, ok := raw["reasoning"]; ok {
		if json.Unmarshal(v, &ans.Reasoning) != nil {
			problems = append(problems, "reasoning must be a string")
		} else if r := strings.TrimSpace(ans.Reasoning); r == "" || utf8.RuneCountInString(r) > maxReasoningLength {
			problems = append(problems, "reasoning must be 1 to 4000 characters")
		}
	}
	if v, ok := raw["evidence_ids"]; ok {
		var ids []string
		switch {
		case json.Unmarshal(v, &ids) != nil || bytes.Equal(bytes.TrimSpace(v), []byte("null")):
			problems = append(problems, "evidence_ids must be an array of strings")
		case len(ids) > maxEvidenceIDs:
			problems = append(problems, "evidence_ids has more than 50 items")
		default:
			for _, id := range ids {
				if id == "" || utf8.RuneCountInString(id) > maxEvidenceIDLength {
					problems = append(problems, "each evidence ID must be 1 to 200 characters")
					break
				}
			}
			ans.EvidenceIDs = ids
		}
	}
	if len(problems) == 0 && ans.Verdict != VerdictNeedsManualTriage && len(ans.EvidenceIDs) == 0 {
		problems = append(problems, `a "fraud" or "legitimate" verdict must cite at least one evidence ID`)
	}
	if len(problems) > 0 {
		return fail(problems...)
	}
	ans.Reasoning = strings.TrimSpace(ans.Reasoning)
	if ans.EvidenceIDs == nil {
		ans.EvidenceIDs = []string{}
	}
	return ans, nil
}

// CheckEvidence returns an *UnknownEvidenceError (errors.Is ErrUnknownEvidence)
// listing every cited ID that is not in known, the evidence the run's tool
// results offered. It is pure.
func CheckEvidence(cited []string, known map[string]bool) error {
	var unknown []string
	seen := map[string]bool{}
	for _, id := range cited {
		if !known[id] && !seen[id] {
			seen[id] = true
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return &UnknownEvidenceError{IDs: unknown}
	}
	return nil
}
