package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConversionMixedActionOutcomesRetainRequirementsInEitherOrder(t *testing.T) {
	for _, typed := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("typed=%v/reverse=%v", typed, reverse), func(t *testing.T) {
				text := "Use JSON request logs. Example only: payload=demo."
				units := conversionUnits(text)
				guidance := []Guidance{{ID: "required", Text: "Use JSON request logs."}, {ID: "example", Text: "Example only: payload=demo."}}
				if reverse {
					guidance[0], guidance[1] = guidance[1], guidance[0]
				}
				o := RequirementOutcome{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{guidance[0].ID, guidance[1].ID}, GuidanceSources: map[string]SourceExcerpt{"required": {}, "example": {}}}
				rules := []json.RawMessage{}
				want := "guidance"
				if typed {
					o.Rules = []string{"TYPED"}
					rules = append(rules, json.RawMessage(`{"id":"TYPED"}`))
					want = "partial"
				}
				result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{o}}
				reviewed := false
				model := func(_ context.Context, _, prompt string) ([]byte, error) {
					if strings.HasPrefix(prompt, conversionRewriteContract) {
						raw, _ := identityConversionRefinement(prompt)
						var response conversionRewrites
						_ = json.Unmarshal(raw, &response)
						entry := response.ByGuidance["example"]
						entry.Status, entry.Instructions, entry.Reason = "informational", []string{}, "An illustration, not an adopted value"
						response.ByGuidance["example"] = entry
						return json.Marshal(response)
					}
					if strings.HasPrefix(prompt, conversionReviewContract) {
						var input struct {
							Outcomes []RequirementOutcome `json:"outcomes"`
						}
						_ = json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionReviewContract)), &input)
						if input.Outcomes[0].Outcome != want || strings.Contains(input.Outcomes[0].Reason, "illustration") {
							t.Fatal("review received a misleading mixed-unit classification", input.Outcomes)
						}
						reviewed = true
					}
					return identityReviewForResult(result)
				}
				kept, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
				if !reviewed || len(next) != 1 || next[0].Text != "Use JSON request logs." || len(kept) != len(rules) || result.Requirements[0].Outcome != want {
					t.Fatal("mixed section lost an adopted requirement", result.Requirements, kept, next)
				}
			})
		}
	}
}

// Batch tests isolate extraction; refinement has separate boundary tests below.
func identityConversionRefinement(prompt string) ([]byte, bool) {
	if strings.HasPrefix(prompt, conversionQualificationContract) {
		var input struct {
			Source  []SourceUnit    `json:"source"`
			Targets map[string]bool `json:"targetUnits"`
		}
		_ = json.NewDecoder(strings.NewReader(strings.TrimPrefix(prompt, conversionQualificationContract))).Decode(&input)
		rows := []qualificationRow{}
		for _, u := range input.Source {
			if input.Targets != nil && !input.Targets[u.ID] {
				continue
			}
			rows = append(rows, qualificationRow{Unit: u.ID, Actions: []conversionAction{}})
		}
		raw, _ := json.Marshal(map[string]any{"units": rows})
		return raw, true
	}

	if strings.HasPrefix(prompt, conversionRewriteContract) {
		var input struct {
			Source       []SourceUnit        `json:"source"`
			Guidance     []Guidance          `json:"guidance"`
			ConditionIDs map[string][]string `json:"conditionIdsByAction"`
		}
		_ = json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionRewriteContract)), &input)
		result := conversionRewrites{ByGuidance: map[string]conversionRewrite{}}
		for _, g := range input.Guidance {
			owner := ""
			for _, u := range input.Source {
				if g.ID == "G-"+strings.ToUpper(Digest([]byte(u.ID))[:16]) {
					owner = u.ID
				}
			}
			for _, u := range input.Source {
				if strings.Contains(u.Text, g.Text) && (owner == "" || owner == u.ID) {
					result.ByGuidance[g.ID] = conversionRewrite{ConditionIDs: input.ConditionIDs[g.ID], Status: "clear", Instructions: []string{g.Text}, Reason: "Identity test response", Evidence: []conversionEvidence{{Unit: u.ID, Quote: g.Text}}}
					break
				}
			}
		}
		raw, _ := json.Marshal(result)
		var wire map[string]any
		_ = json.Unmarshal(raw, &wire)
		for id, values := range input.ConditionIDs {
			if row, ok := wire["byGuidance"].(map[string]any)[id].(map[string]any); ok {
				row["conditionIds"] = values
			}
		}
		raw, _ = json.Marshal(wire)
		return raw, true
	}
	if strings.HasPrefix(prompt, conversionReviewContract) {
		var input struct {
			Source []SourceUnit `json:"source"`
		}
		_ = json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionReviewContract)), &input)
		result := conversionReview{ReviewedUnits: []string{}, Findings: []conversionReviewFinding{}}
		for _, u := range input.Source {
			result.ReviewedUnits = append(result.ReviewedUnits, u.ID)
		}
		raw, _ := json.Marshal(result)
		return raw, true
	}
	return nil, false
}

func refinementFixture() (Conversion, []json.RawMessage, []Guidance) {
	text := "All production applications must use shared.yaml unless an explicit application value exists. Scheduled batch applications are exempt.\n\nService-level values override shared defaults."
	units := conversionUnits(text)
	result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{}}
	guidance := []Guidance{}
	for i, u := range units {
		id := []string{"G-A", "G-B"}[i]
		guidance = append(guidance, Guidance{ID: id, Text: u.Text})
		result.Requirements = append(result.Requirements, RequirementOutcome{Unit: u.ID, Outcome: "guidance", Guidance: []string{id}, Rules: []string{}, GuidanceSources: map[string]SourceExcerpt{id: {Start: u.Start, End: u.End}}})
	}
	return result, nil, guidance
}

func TestConversionRefinementRewritesAndPreservesSourceOffsets(t *testing.T) {
	result, rules, guidance := refinementFixture()
	calls := []string{}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			calls = append(calls, "rewrite")
			out := conversionRewrites{ByGuidance: map[string]conversionRewrite{
				"G-A": {Status: "clear", Instructions: []string{"For production applications, use shared.yaml unless an explicit application value exists. Scheduled batch applications are exempt."}, Reason: "Scoped requirement", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}},
				"G-B": {Status: "clear", Instructions: []string{"Apply service-level values over shared defaults."}, Reason: "Override requirement", Evidence: []conversionEvidence{{Unit: result.Units[1].ID, Quote: result.Units[1].Text}}},
			}}
			return json.Marshal(out)
		}
		calls = append(calls, "review")
		if !strings.Contains(prompt, "Scheduled batch applications are exempt.") || !strings.Contains(prompt, "Apply service-level values") {
			t.Fatal("review lost source or candidate instructions")
		}
		return identityReviewForResult(result)
	}
	_, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
	if strings.Join(calls, ",") != "rewrite,review" || len(next) != 2 || next[1].Text != "Apply service-level values over shared defaults." {
		t.Fatal(calls, next)
	}
	for i, o := range result.Requirements {
		if len(o.Guidance) != 1 || o.Guidance[0] != next[i].ID {
			t.Fatal(o, next)
		}
		span := o.GuidanceSources[next[i].ID]
		if result.Original[span.Start:span.End] != result.Units[i].Text {
			t.Fatal("rewriting changed original source offsets", span)
		}
	}
}

func identityReviewForResult(result Conversion) ([]byte, error) {
	review := conversionReview{ReviewedUnits: []string{}, Findings: []conversionReviewFinding{}}
	for _, u := range result.Units {
		review.ReviewedUnits = append(review.ReviewedUnits, u.ID)
	}
	return json.Marshal(review)
}

func sourceConflictTestResponse(prompt, status, reason string, evidence []conversionEvidence) ([]byte, bool) {
	if !strings.HasPrefix(prompt, conversionSourceConflictContract) {
		return nil, false
	}
	var input struct {
		Units []string `json:"unitsToCheck"`
	}
	_ = json.NewDecoder(strings.NewReader(strings.TrimPrefix(prompt, conversionSourceConflictContract))).Decode(&input)
	entries := map[string]conversionSourceConflict{}
	participants := []string{}
	if status == "conflict" {
		for _, e := range evidence {
			participants = conversionSourceNames(participants, []string{e.Unit})
		}
	}
	for _, id := range input.Units {
		entries[id] = conversionSourceConflict{Status: status, Reason: reason, Evidence: evidence, ConflictingUnits: participants}
	}
	raw, _ := json.Marshal(map[string]any{"byUnit": entries})
	return raw, true
}

func TestConversionRefinementBlocksConflictingRulesButKeepsIndependentRules(t *testing.T) {
	result, rules, guidance := refinementFixture()
	result.Units[1].Text = "Shared defaults override explicit application values."
	guidance[1].Text = result.Units[1].Text
	extra := SourceUnit{ID: "independent", Text: "Redact credentials from logs."}
	result.Units = append(result.Units, extra)
	result.Requirements = append(result.Requirements, RequirementOutcome{Unit: extra.ID, Outcome: "guidance", Guidance: []string{"G-C"}, GuidanceSources: map[string]SourceExcerpt{"G-C": {}}})
	guidance = append(guidance, Guidance{ID: "G-C", Text: extra.Text})
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if raw, ok := sourceConflictTestResponse(prompt, "conflict", "These passages assign different priorities to shared and service configuration.", []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: result.Units[1].ID, Quote: result.Units[1].Text}}); ok {
			return raw, nil
		}
		if raw, ok := identityConversionRefinement(prompt); ok && strings.HasPrefix(prompt, conversionRewriteContract) {
			return raw, nil
		}
		var review conversionReview
		raw, _ := identityReviewForResult(result)
		_ = json.Unmarshal(raw, &review)
		review.Findings = []conversionReviewFinding{{Unit: result.Units[0].ID, Kind: "conflict", Reason: "These passages assign different priorities to shared and service configuration.", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: result.Units[1].ID, Quote: result.Units[1].Text}}}}
		review.Findings = append(review.Findings, review.Findings[0])
		return json.Marshal(review)
	}
	_, next := refineConversionRules(context.Background(), "claude-code", &result, rules, guidance, model)
	if len(next) != 1 || next[0].Text != extra.Text || result.Requirements[0].Outcome != "ambiguous" || result.Requirements[1].Outcome != "ambiguous" {
		t.Fatal(next, result.Requirements)
	}
	if len(result.Requirements[0].RelatedSources) != 2 {
		t.Fatal("conflict quotes were lost", result.Requirements[0])
	}
	for _, outcome := range result.Requirements[:2] {
		if strings.Count(outcome.Reason, "These passages assign different priorities") != 1 || strings.Count(outcome.Reason, "Which of the quoted requirements should take precedence?") != 1 {
			t.Fatal("repeated findings duplicated the question", outcome.Reason)
		}
	}
}

func TestConversionRefinementRejectsMissingConditionsInventedEvidenceAndReviewFailure(t *testing.T) {
	for _, problem := range []string{"condition", "invented_quote", "missing_unit", "duplicate_unit", "missing_findings", "agent_failed"} {
		t.Run(problem, func(t *testing.T) {
			result, rules, guidance := refinementFixture()
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					raw, _ := identityConversionRefinement(prompt)
					if problem == "invented_quote" {
						raw = []byte(strings.ReplaceAll(string(raw), "All production applications must use shared.yaml unless an explicit application value exists. Scheduled batch applications are exempt.", "Invented policy"))
					}
					return raw, nil
				}
				if problem == "agent_failed" {
					return nil, errors.New("agent_failed")
				}
				raw, _ := identityReviewForResult(result)
				var review conversionReview
				_ = json.Unmarshal(raw, &review)
				switch problem {
				case "condition":
					review.Findings = []conversionReviewFinding{{Unit: result.Units[0].ID, Kind: "omission", Reason: "Preserve the production scope and batch exception.", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}}}
				case "missing_unit":
					review.ReviewedUnits = review.ReviewedUnits[:1]
				case "duplicate_unit":
					review.ReviewedUnits = []string{result.Units[0].ID, result.Units[0].ID}
				case "missing_findings":
					review.Findings = nil
				}
				return json.Marshal(review)
			}
			_, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
			if problem == "condition" {
				if len(next) != 1 || result.Requirements[0].Outcome != "not_processed" {
					t.Fatal(next, result.Requirements)
				}
			} else if len(next) != 0 || result.Requirements[0].Outcome != "not_processed" {
				t.Fatal("unreviewed rules escaped", next, result.Requirements)
			}
		})
	}
}

func TestConversionRefinementReviewsTypedChecksAndBlocksBroadenedScope(t *testing.T) {
	units := conversionUnits("Only production HTTP routes require request.duration.\n\nAll applications require service.name on traces.")
	result := Conversion{Units: units, Requirements: []RequirementOutcome{
		{Unit: units[0].ID, Outcome: "mapped", Rules: []string{"R-DURATION"}},
		{Unit: units[1].ID, Outcome: "mapped", Rules: []string{"R-NAME"}},
	}}
	rules := []json.RawMessage{json.RawMessage(`{"id":"R-DURATION"}`), json.RawMessage(`{"id":"R-NAME"}`)}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
		return json.Marshal(conversionReview{ReviewedUnits: []string{units[0].ID, units[1].ID}, Findings: []conversionReviewFinding{{Unit: units[0].ID, Kind: "unsupported", Reason: "The check drops production scope.", Evidence: []conversionEvidence{{Unit: units[0].ID, Quote: units[0].Text}}}}})
	}
	kept, guidance := refineConversionRules(context.Background(), "codex", &result, rules, nil, model)
	if len(kept) != 1 || !strings.Contains(string(kept[0]), "R-NAME") || len(guidance) != 0 || result.Requirements[0].Outcome != "not_processed" {
		t.Fatal(kept, guidance, result.Requirements)
	}
}

func TestConversionRefinementBatchesRewritesAndReviewsWholeSource(t *testing.T) {
	result := Conversion{Units: []SourceUnit{}, Requirements: []RequirementOutcome{}}
	guidance := []Guidance{}
	for i := 0; i < 13; i++ {
		id := string(rune('a' + i))
		text := "Preserve setting " + id + "."
		result.Units = append(result.Units, SourceUnit{ID: id, Text: text})
		result.Requirements = append(result.Requirements, RequirementOutcome{Unit: id, Outcome: "guidance", Guidance: []string{id}, GuidanceSources: map[string]SourceExcerpt{id: {}}})
		guidance = append(guidance, Guidance{ID: id, Text: text})
	}
	var started atomic.Int32
	allStarted := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reviews := 0
	model := func(ctx context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			var input struct {
				Source   []SourceUnit      `json:"source"`
				Owners   map[string]string `json:"guidanceOwners"`
				Guidance []Guidance        `json:"guidance"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionRewriteContract)), &input); err != nil {
				return nil, err
			}
			if len(input.Source) != 13 || len(input.Owners) != len(input.Guidance) {
				return nil, errors.New("rewrite request lost its source or included owners from another batch")
			}
			if started.Add(1) == 3 {
				close(allStarted)
			}
			select {
			case <-allStarted:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			reviews++
		}
		raw, _ := identityConversionRefinement(prompt)
		return raw, nil
	}
	_, next := refineConversionRules(ctx, "codex", &result, nil, guidance, model)
	if len(result.Attempts) != 4 || reviews != 1 || len(next) != 13 {
		t.Fatal(result.Attempts, reviews, next)
	}
	for index, want := range []int{6, 6, 1} {
		if attempt := result.Attempts[index]; attempt.Batch != index+1 || attempt.Units != want || attempt.Status != "completed" {
			t.Fatalf("rewrite attempts are not in source order: %+v", result.Attempts)
		}
	}
	for index, g := range next {
		if g.Text != guidance[index].Text {
			t.Fatalf("rewrite output order changed: got %q want %q", g.Text, guidance[index].Text)
		}
	}
}

func TestConversionRefinementCorrectsMissingExceptionThenReviewsAgain(t *testing.T) {
	result, rules, guidance := refinementFixture()
	rewrites, reviews := 0, 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			rewrites++
			raw, _ := identityConversionRefinement(prompt)
			var out conversionRewrites
			_ = json.Unmarshal(raw, &out)
			if rewrites == 1 {
				entry := out.ByGuidance["G-A"]
				entry.Instructions = []string{"Use shared.yaml for production applications."}
				out.ByGuidance["G-A"] = entry
			} else {
				if len(out.ByGuidance) != 1 || !strings.Contains(prompt, "The batch exemption was dropped.") {
					t.Fatal("correction lost its scope or review feedback")
				}
			}
			return json.Marshal(out)
		}
		reviews++
		raw, _ := identityReviewForResult(result)
		var review conversionReview
		_ = json.Unmarshal(raw, &review)
		if reviews == 1 {
			review.Findings = []conversionReviewFinding{{Unit: result.Units[0].ID, Kind: "omission", Reason: "The batch exemption was dropped.", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}}}
		}
		return json.Marshal(review)
	}
	_, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
	if rewrites != 2 || reviews != 2 || len(next) != 2 || !strings.Contains(next[0].Text, "unless") || !strings.Contains(next[0].Text, "exempt") {
		t.Fatal(rewrites, reviews, next)
	}
	if result.Requirements[0].Outcome != "guidance" {
		t.Fatal("a corrected and reviewed requirement remained blocked", result.Requirements)
	}
}

func TestConversionEvidenceResolvesOnlyUnambiguousWhitespaceChanges(t *testing.T) {
	for _, test := range []struct {
		name, source, quote, want string
		valid                     bool
	}{
		{"line wrapping", "Keep the value\n  unless overridden.", "Keep the value unless overridden.", "Keep the value\n  unless overridden.", true},
		{"nonbreaking spaces", "Set\u00a0the key to required.", "Set the key to required.", "Set\u00a0the key to required.", true},
		{"unicode offsets", "説明: 値\n を保持する。", "値 を保持する。", "値\n を保持する。", true},
		{"ambiguous", "Set\n A. Set\tA.", "Set A.", "", false},
		{"changed literal", "Set key to 'required'.", `Set key to "required".`, "", false},
		{"invented", "Keep errors private.", "Export errors.", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			evidence := []conversionEvidence{{Unit: "unit", Quote: test.quote}}
			valid := conversionValidEvidence(evidence, map[string]SourceUnit{"unit": {ID: "unit", Text: test.source}}, "unit")
			if valid != test.valid || valid && evidence[0].Quote != test.want {
				t.Fatalf("valid=%v quote=%q", valid, evidence[0].Quote)
			}
		})
	}
}

func TestConversionRewriteFailureKeepsOtherChunksAndStillReviewsWholeSource(t *testing.T) {
	for _, reviewFails := range []bool{false, true} {
		t.Run(fmt.Sprint("reviewFails=", reviewFails), func(t *testing.T) {
			result := Conversion{Requirements: []RequirementOutcome{}}
			guidance := []Guidance{}
			for i := 0; i < 13; i++ {
				id, text := fmt.Sprintf("u-%d", i), fmt.Sprintf("Preserve configuration key %d.", i)
				result.Units = append(result.Units, SourceUnit{ID: id, Text: text})
				result.Requirements = append(result.Requirements, RequirementOutcome{Unit: id, Outcome: "guidance", Rules: []string{}, Guidance: []string{id}, GuidanceSources: map[string]SourceExcerpt{id: {}}})
				guidance = append(guidance, Guidance{ID: id, Text: text})
			}
			reviewed := false
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					var input struct {
						Guidance []Guidance `json:"guidance"`
					}
					_ = json.NewDecoder(strings.NewReader(strings.TrimPrefix(prompt, conversionRewriteContract))).Decode(&input)
					if input.Guidance[0].ID == "u-6" {
						return []byte(`{"byGuidance":{}}`), nil
					}
				} else {
					reviewed = true
					if !strings.Contains(prompt, "Preserve configuration key 6.") || !strings.Contains(prompt, "Preserve configuration key 12.") {
						t.Fatal("review lost failed or later source context")
					}
					if reviewFails {
						return nil, errors.New("agent_failed")
					}
				}
				raw, _ := identityConversionRefinement(prompt)
				return raw, nil
			}
			_, kept := refineConversionRules(context.Background(), "codex", &result, nil, guidance, model)
			want := 7
			if reviewFails {
				want = 0
			}
			if !reviewed || len(kept) != want {
				t.Fatalf("review=%v kept=%d, want %d", reviewed, len(kept), want)
			}
			for i, outcome := range result.Requirements {
				if (reviewFails || i >= 6 && i < 12) && outcome.Outcome != "not_processed" {
					t.Fatalf("failed unit escaped: %+v", outcome)
				}
			}
		})
	}
}

func TestConversionRefinementKeepsConflictsAcrossRepairAndBlocksDependentRewrite(t *testing.T) {
	result, rules, guidance := refinementFixture()
	opposite := SourceUnit{ID: "opposite-priority", Text: "Shared defaults override explicit application values."}
	result.Units = append(result.Units, opposite)
	u := SourceUnit{ID: "dependent", Text: "Set the request label."}
	result.Units = append(result.Units, u)
	result.Requirements = append(result.Requirements, RequirementOutcome{Unit: u.ID, Outcome: "guidance", Guidance: []string{"G-C"}, GuidanceSources: map[string]SourceExcerpt{"G-C": {}}})
	guidance = append(guidance, Guidance{ID: "G-C", Text: u.Text})
	reviews := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if raw, ok := sourceConflictTestResponse(prompt, "conflict", "Which priority applies?", []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: opposite.ID, Quote: opposite.Text}}); ok {
			return raw, nil
		}
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			var out conversionRewrites
			_ = json.Unmarshal(raw, &out)
			if entry, ok := out.ByGuidance["G-C"]; ok {
				entry.Evidence = append(entry.Evidence, conversionEvidence{Unit: result.Units[0].ID, Quote: result.Units[0].Text})
				out.ByGuidance["G-C"] = entry
			}
			return json.Marshal(out)
		}
		reviews++
		raw, _ := identityReviewForResult(result)
		var review conversionReview
		_ = json.Unmarshal(raw, &review)
		if reviews == 1 {
			review.Findings = []conversionReviewFinding{
				{Unit: result.Units[0].ID, Kind: "conflict", Reason: "Which priority applies?", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}},
				{Unit: result.Units[1].ID, Kind: "omission", Reason: "Keep the application scope.", Evidence: []conversionEvidence{{Unit: result.Units[1].ID, Quote: result.Units[1].Text}}},
			}
		}
		return json.Marshal(review)
	}
	_, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
	if reviews != 2 || len(next) != 1 || next[0].Text != result.Units[1].Text {
		t.Fatal(reviews, next)
	}
	if result.Requirements[0].Outcome != "ambiguous" || result.Requirements[2].Outcome != "ambiguous" {
		t.Fatal("a later review erased the conflict", result.Requirements)
	}
}

func TestConversionRefinementRepairsDraftConflictInsteadOfBlamingSource(t *testing.T) {
	for _, origin := range []string{"rewrite", "review"} {
		t.Run(origin, func(t *testing.T) {
			result, rules, guidance := refinementFixture()
			result.Units[0].Text = "When config.enabled is true, render configuration unless an explicit value exists. Configuration rendering does not attach the SDK."
			result.Units[1].Text = "SDK_ATTACHMENT controls SDK attachment separately."
			for i := range guidance {
				guidance[i].Text = result.Units[i].Text
			}
			rewrites, reviews, sourceChecks := 0, 0, 0
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionSourceConflictContract) {
					sourceChecks++
					if strings.Contains(prompt, "Attach the SDK whenever") || strings.Contains(prompt, "reviewFindings") || strings.Contains(prompt, "rewrites") {
						t.Fatal("source-only check received generated claims", prompt)
					}
					raw, _ := sourceConflictTestResponse(prompt, "compatible", "The flag only renders configuration, with an explicit-value exception. SDK_ATTACHMENT separately controls SDK attachment.", []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: result.Units[1].ID, Quote: result.Units[1].Text}})
					return raw, nil
				}
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					rewrites++
					raw, _ := identityConversionRefinement(prompt)
					var out conversionRewrites
					_ = json.Unmarshal(raw, &out)
					if rewrites == 1 {
						entry := out.ByGuidance["G-A"]
						if origin == "rewrite" {
							entry.Status, entry.Instructions = "conflict", []string{}
							entry.Reason = "Does rendering configuration attach the SDK?"
						} else {
							entry.Instructions = []string{"Attach the SDK whenever config.enabled is true."}
						}
						out.ByGuidance["G-A"] = entry
					} else if !strings.Contains(prompt, "The source passages are compatible") {
						t.Fatal("correction did not receive source-only explanation")
					}
					return json.Marshal(out)
				}
				reviews++
				if reviews == 1 && origin == "review" {
					return json.Marshal(conversionReview{ReviewedUnits: []string{result.Units[0].ID, result.Units[1].ID}, Findings: []conversionReviewFinding{{Unit: result.Units[0].ID, Kind: "conflict", Reason: "The draft attaches the SDK but the source only renders configuration.", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}}}})
				}
				return identityReviewForResult(result)
			}
			_, next := refineConversionRules(context.Background(), "claude-code", &result, rules, guidance, model)
			if rewrites != 2 || reviews != 2 || sourceChecks != 1 || len(next) != 2 || next[0].Text != result.Units[0].Text {
				t.Fatal(rewrites, reviews, sourceChecks, next, result.Requirements)
			}
			for _, outcome := range result.Requirements {
				if outcome.Outcome != "guidance" || len(outcome.RelatedSources) > 0 {
					t.Fatal("a converter mistake became an author conflict", outcome)
				}
			}
		})
	}
}

func TestConversionSourceConflictRetryReplacesRejectedMap(t *testing.T) {
	result, _, _ := refinementFixture()
	owner := result.Units[0]
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		calls++
		raw, _ := sourceConflictTestResponse(prompt, "compatible", "Apply the shared defaults with the explicit-value exception.", []conversionEvidence{{Unit: owner.ID, Quote: owner.Text}})
		if calls == 1 {
			var out conversionSourceConflicts
			_ = json.Unmarshal(raw, &out)
			out.ByUnit["unexpected"] = out.ByUnit[owner.ID]
			return json.Marshal(out)
		}
		return raw, nil
	}
	next := confirmConversionSourceConflicts(context.Background(), "codex", &result, map[string]conversionReviewFinding{owner.ID: {Unit: owner.ID, Kind: "conflict"}}, nil, map[string]conversionReviewFinding{}, model)
	if calls != 2 || len(next) != 1 || next[0].Kind != "unsupported" {
		t.Fatal("a rejected map contaminated a valid retry", calls, next)
	}
	if len(result.Attempts) != 2 || result.Attempts[0].Phase != "source_conflicts" || result.Attempts[1].Status != "completed" {
		t.Fatal("source-only validation is missing from conversion evidence", result.Attempts)
	}
}

func TestConversionRefinementRetainsBothSidesOfConfirmedConflict(t *testing.T) {
	result, rules, guidance := refinementFixture()
	result.Units[1].Text = "Shared defaults override explicit application values."
	guidance[1].Text = result.Units[1].Text
	independent := SourceUnit{ID: "independent", Text: "Redact credentials from logs."}
	result.Units = append(result.Units, independent)
	result.Requirements = append(result.Requirements, RequirementOutcome{Unit: independent.ID, Outcome: "guidance", Guidance: []string{"G-C"}, GuidanceSources: map[string]SourceExcerpt{"G-C": {}}})
	guidance = append(guidance, Guidance{ID: "G-C", Text: independent.Text})
	sourceChecks, reviews := 0, 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionSourceConflictContract) {
			sourceChecks++
			if sourceChecks > 1 {
				t.Fatal("a confirmed side was sent for another decision")
			}
			raw, _ := sourceConflictTestResponse(prompt, "conflict", "Which configuration should win?", []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: result.Units[1].ID, Quote: result.Units[1].Text}})
			return raw, nil
		}
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
		reviews++
		raw, _ := identityReviewForResult(result)
		var review conversionReview
		_ = json.Unmarshal(raw, &review)
		if reviews == 1 {
			review.Findings = []conversionReviewFinding{
				{Unit: result.Units[0].ID, Kind: "conflict", Reason: "Different priorities", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}},
				{Unit: independent.ID, Kind: "omission", Reason: "Retain redaction before export.", Evidence: []conversionEvidence{{Unit: independent.ID, Quote: independent.Text}}},
			}
		}
		return json.Marshal(review)
	}
	_, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
	if sourceChecks != 1 || reviews != 2 || len(next) != 1 || next[0].Text != independent.Text {
		t.Fatal(sourceChecks, reviews, next)
	}
	for _, outcome := range result.Requirements[:2] {
		if outcome.Outcome != "ambiguous" || !strings.Contains(outcome.Reason, "Which configuration should win?") {
			t.Fatal("a confirmed side lost its question", outcome)
		}
	}
}

func TestConversionRefinementCancellationStopsConflictRepair(t *testing.T) {
	result, rules, guidance := refinementFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rewrites := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			rewrites++
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
		if strings.HasPrefix(prompt, conversionSourceConflictContract) {
			cancel()
			return nil, context.Canceled
		}
		return json.Marshal(conversionReview{ReviewedUnits: []string{result.Units[0].ID, result.Units[1].ID}, Findings: []conversionReviewFinding{
			{Unit: result.Units[0].ID, Kind: "conflict", Reason: "Check priorities.", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}}},
			{Unit: result.Units[1].ID, Kind: "omission", Reason: "Retain service scope.", Evidence: []conversionEvidence{{Unit: result.Units[1].ID, Quote: result.Units[1].Text}}},
		}})
	}
	_, next := refineConversionRules(ctx, "codex", &result, rules, guidance, model)
	if rewrites != 1 || len(next) != 0 || result.Requirements[0].Outcome != "not_processed" || !strings.Contains(result.Requirements[0].Reason, "could not check whether") {
		t.Fatal("cancelled work continued or became a source conflict", rewrites, next, result.Requirements)
	}
}

func TestConversionSourceConflictCheckRejectsUnprovenDecisions(t *testing.T) {
	for _, problem := range []string{"missing_unit", "invented_quote", "one_quote", "context_is_not_second_side", "missing_participant", "unknown_participant", "agent_failed", "unclear"} {
		t.Run(problem, func(t *testing.T) {
			result, _, _ := refinementFixture()
			owner := result.Units[0]
			blocked := map[string]conversionReviewFinding{owner.ID: {Unit: owner.ID, Kind: "conflict"}}
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if problem == "agent_failed" {
					return nil, errors.New("agent_failed")
				}
				status := "conflict"
				if problem == "unclear" {
					status = "unclear"
				}
				raw, _ := sourceConflictTestResponse(prompt, status, "Which applications does this apply to?", []conversionEvidence{{Unit: owner.ID, Quote: owner.Text}})
				if problem == "missing_unit" {
					raw = []byte(`{"byUnit":{}}`)
				} else if problem == "invented_quote" {
					raw = []byte(strings.ReplaceAll(string(raw), owner.Text, "A statement absent from the document."))
				} else if problem == "context_is_not_second_side" {
					var response conversionSourceConflicts
					_ = json.Unmarshal(raw, &response)
					entry := response.ByUnit[owner.ID]
					entry.Evidence = append(entry.Evidence, conversionEvidence{Unit: result.Units[1].ID, Quote: result.Units[1].Text})
					response.ByUnit[owner.ID] = entry
					raw, _ = json.Marshal(response)
				} else if problem == "missing_participant" || problem == "unknown_participant" {
					var response conversionSourceConflicts
					_ = json.Unmarshal(raw, &response)
					entry := response.ByUnit[owner.ID]
					entry.ConflictingUnits = []string{}
					if problem == "unknown_participant" {
						entry.ConflictingUnits = []string{owner.ID, "invented"}
					}
					response.ByUnit[owner.ID] = entry
					raw, _ = json.Marshal(response)
				}
				return raw, nil
			}
			next := confirmConversionSourceConflicts(context.Background(), "codex", &result, blocked, nil, map[string]conversionReviewFinding{}, model)
			want := "review_failed"
			if problem == "unclear" {
				want = "needs_input"
			}
			if len(next) != 1 || next[0].Kind != want || len(blocked) != 0 {
				t.Fatal(next, blocked)
			}
		})
	}
}

func TestConversionConfirmedOverlappingConflictsRetainEveryPassage(t *testing.T) {
	units := conversionUnits("Set priority to A.\n\nSet priority to B.\n\nSet priority to C.")
	result := Conversion{Units: units}
	confirmed := map[string]conversionReviewFinding{}
	modelCalls := 0
	model := func(_ context.Context, _, _ string) ([]byte, error) {
		modelCalls++
		entries := map[string]conversionSourceConflict{}
		for _, i := range []int{0, 2} {
			entries[units[i].ID] = conversionSourceConflict{Status: "conflict", Reason: "Resolve priority " + []string{"A", "B", "C"}[i] + " versus B?", ConflictingUnits: []string{units[i].ID, units[1].ID}, Evidence: []conversionEvidence{{Unit: units[i].ID, Quote: units[i].Text}, {Unit: units[1].ID, Quote: units[1].Text}}}
		}
		return json.Marshal(conversionSourceConflicts{ByUnit: entries})
	}
	blocked := map[string]conversionReviewFinding{}
	findings := []conversionReviewFinding{{Unit: units[0].ID, Kind: "conflict"}, {Unit: units[2].ID, Kind: "conflict"}}
	_ = confirmConversionSourceConflicts(context.Background(), "codex", &result, blocked, findings, confirmed, model)
	blocked[units[1].ID] = conversionReviewFinding{Unit: units[1].ID, Kind: "conflict"}
	next := confirmConversionSourceConflicts(context.Background(), "codex", &result, blocked, []conversionReviewFinding{{Unit: units[1].ID, Kind: "conflict"}}, confirmed, model)
	if modelCalls != 1 || len(next) != 1 || len(next[0].Evidence) != 3 || len(next[0].ConflictingUnits) != 3 || !strings.Contains(next[0].Reason, "A versus B?") || !strings.Contains(next[0].Reason, "C versus B?") {
		t.Fatal(modelCalls, next)
	}
	if len(blocked[units[1].ID].Evidence) != 3 {
		t.Fatal("repair lost an earlier conflict", blocked)
	}
}

func TestConversionConflictContextDoesNotBlockClearRequirement(t *testing.T) {
	result, rules, guidance := refinementFixture()
	result.Units[0].Text = "When both files set a key, service.yaml overrides shared.yaml."
	result.Units[1].Text = "When both files set a key, shared.yaml overrides service.yaml."
	for i := range guidance {
		guidance[i].Text = result.Units[i].Text
	}
	clear := SourceUnit{ID: "clear-rendering", Text: "Render organization defaults unless an explicit application value exists. Batch applications are exempt."}
	result.Units = append(result.Units, clear)
	result.Requirements = append(result.Requirements, RequirementOutcome{Unit: clear.ID, Outcome: "guidance", Guidance: []string{"G-C"}, GuidanceSources: map[string]SourceExcerpt{"G-C": {}}})
	guidance = append(guidance, Guidance{ID: "G-C", Text: clear.Text})
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
		if strings.HasPrefix(prompt, conversionSourceConflictContract) {
			evidence := []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: result.Units[1].ID, Quote: result.Units[1].Text}, {Unit: clear.ID, Quote: clear.Text}}
			entry := conversionSourceConflict{Status: "conflict", Reason: "Which file should override the other?", Evidence: evidence, ConflictingUnits: []string{result.Units[0].ID, result.Units[1].ID}}
			return json.Marshal(conversionSourceConflicts{ByUnit: map[string]conversionSourceConflict{result.Units[0].ID: entry}})
		}
		return json.Marshal(conversionReview{ReviewedUnits: []string{result.Units[0].ID, result.Units[1].ID, clear.ID}, Findings: []conversionReviewFinding{{Unit: result.Units[0].ID, Kind: "conflict", Reason: "Incompatible file priorities", Evidence: []conversionEvidence{{Unit: result.Units[0].ID, Quote: result.Units[0].Text}, {Unit: result.Units[1].ID, Quote: result.Units[1].Text}, {Unit: clear.ID, Quote: clear.Text}}}}})
	}
	_, next := refineConversionRules(context.Background(), "codex", &result, rules, guidance, model)
	if len(next) != 1 || next[0].Text != clear.Text || result.Requirements[2].Outcome != "guidance" {
		t.Fatal("supporting context was treated as contradictory", next, result.Requirements)
	}
	for _, o := range result.Requirements[:2] {
		if o.Outcome != "ambiguous" {
			t.Fatal("actual conflict escaped", o)
		}
	}
}

func TestConversionRefinementRecoversEveryRejectedUnitAndRetainsMissingSources(t *testing.T) {
	text := "Map service.name from the application name when instrumentation is enabled.\n\nFollow the Required privacy policy.\n\nExample only: interval=100ms."
	units := conversionUnits(text)
	result := Conversion{Original: text, Units: units, Issues: []ConversionIssue{{Kind: "unreadable", Source: "Confluence ri:page: Required privacy policy"}}}
	for _, u := range units {
		result.Requirements = append(result.Requirements, RequirementOutcome{Unit: u.ID, Outcome: "not_processed", Failure: "unproven_literals", Reason: "Rejected batch", Uncovered: []string{u.Text}})
	}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			var out conversionRewrites
			_ = json.Unmarshal(raw, &out)
			if len(out.ByGuidance) != 3 {
				t.Fatal("recovery skipped a rejected unit", out)
			}
			for id, entry := range out.ByGuidance {
				entry.Reason = "Reviewed against the source"
				if strings.HasPrefix(entry.Instructions[0], "Example") {
					entry.Status = "informational"
					entry.Instructions = []string{}
				}
				out.ByGuidance[id] = entry
			}
			return json.Marshal(out)
		}
		return identityReviewForResult(result)
	}
	_, next := refineConversionRules(context.Background(), "codex", &result, nil, nil, model)
	if len(next) != 1 || next[0].Text != units[0].Text {
		t.Fatal(next)
	}
	clear := result.Requirements[0]
	if clear.Outcome != "guidance" || clear.Reason != "Reviewed against the source" || clear.Failure != "" || len(clear.Uncovered) > 0 {
		t.Fatal("recovery retained stale failure", clear)
	}
	if len(result.Requirements[1].MissingSources) != 1 || result.Requirements[1].Outcome != "ambiguous" {
		t.Fatal("missing policy became usable", result.Requirements[1])
	}
	if result.Requirements[2].Outcome != "informational" || len(result.Requirements[2].Guidance) != 0 {
		t.Fatal("example became a rule", result.Requirements[2])
	}
}

func TestSourceQualificationsSurviveParaphrasingAndKeepConditionalChecksWritten(t *testing.T) {
	text := "Record green.duration. Only enable generation when feature.ready is true. Record blue.total. Attach the separate runtime.\n\nAttachment is optional unless the runtime is already supplied."
	units := conversionUnits(text)
	conditions := []conversionEvidence{{Unit: units[0].ID, Quote: "Only enable generation when feature.ready is true."}}
	rows := []qualificationRow{{Unit: units[0].ID, Actions: []conversionAction{
		{Quote: "Record green.duration.", Conditions: conditions, Reason: "Generation gate applies only to green duration"},
		{Quote: "Record blue.total.", Conditions: []conversionEvidence{}, Reason: "Independent unqualified blue metric"},
		{Quote: "Attach the separate runtime.", Conditions: []conversionEvidence{{Unit: units[1].ID, Quote: units[1].Text}}, Reason: "Separate attachment boundary"},
	}}, {Unit: units[1].ID, Actions: []conversionAction{}}}
	result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "partial", Rules: []string{"GREEN", "BLUE"}, Guidance: []string{"G-OLD"}}, {Unit: units[1].ID, Outcome: "informational"}}}
	rules := []json.RawMessage{json.RawMessage(`{"id":"GREEN","check":{"type":"metric.required","name":"green.duration"}}`), json.RawMessage(`{"id":"BLUE","check":{"type":"metric.required","name":"blue.total"}}`)}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionQualificationContract) {
			return json.Marshal(map[string]any{"units": rows})
		}
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
		return identityReviewForResult(result)
	}
	ctx, ok := loadConversionQualifications(context.Background(), "codex", &result, model)
	if !ok {
		t.Fatal(result)
	}
	kept, next := refineConversionRules(ctx, "codex", &result, rules, []Guidance{{ID: "G-OLD", Text: units[0].Text}}, model)
	if len(kept) != 1 || !strings.Contains(string(kept[0]), "BLUE") || len(next) != 2 {
		t.Fatal(kept, next, result.Requirements)
	}
	if !strings.Contains(next[0].Text, "feature.ready") || strings.Contains(next[0].Text, "already supplied") || !strings.Contains(next[1].Text, "already supplied") || strings.Contains(next[1].Text, "feature.ready") {
		t.Fatal("conditions leaked between independent actions", next)
	}
	if len(next[0].RelatedRules) > 0 {
		t.Fatal("dangling typed reference", next[0])
	}
	if qualifiedConversionInstruction(conditions[0].Quote, conditions) != conditions[0].Quote {
		t.Fatal("duplicated exact condition")
	}
}

func TestSourceQualificationsRejectInventedMissingAndDuplicateSources(t *testing.T) {
	for _, problem := range []string{"invented", "missing", "duplicate", "agent_failed"} {
		t.Run(problem, func(t *testing.T) {
			result, _, _ := refinementFixture()
			model := func(_ context.Context, _ string, prompt string) ([]byte, error) {
				if !strings.HasPrefix(prompt, conversionQualificationContract) {
					raw, _ := identityConversionRefinement(prompt)
					return raw, nil
				}
				if problem == "agent_failed" {
					return nil, errors.New("agent_failed")
				}
				rows := []qualificationRow{{Unit: result.Units[0].ID, Actions: []conversionAction{}}, {Unit: result.Units[1].ID, Actions: []conversionAction{}}}
				switch problem {
				case "invented":
					rows[0].Actions = []conversionAction{{Quote: "Invented enablement condition", Conditions: []conversionEvidence{}, Reason: "Invented action must fail"}}
				case "missing":
					rows = rows[:1]
				case "duplicate":
					rows[1].Unit = rows[0].Unit
				}
				return json.Marshal(map[string]any{"units": rows})
			}
			ctx, ok := loadConversionQualifications(context.Background(), "claude-code", &result, model)
			if problem == "agent_failed" {
				if ok || result.Requirements[0].Outcome != "not_processed" {
					t.Fatal(result)
				}
				return
			}
			failures, _ := ctx.Value(conversionQualificationFailuresKey{}).(map[string]string)
			if !ok || len(failures) == 0 {
				t.Fatal("invalid source rows were accepted", result)
			}
			_, guidance := refineConversionRules(ctx, "claude-code", &result, nil, []Guidance{{ID: "G-A", Text: result.Units[0].Text}, {ID: "G-B", Text: result.Units[1].Text}}, model)
			for _, o := range result.Requirements {
				if _, failed := failures[o.Unit]; failed && o.Outcome != "not_processed" {
					t.Fatal("unverified action reached usable guidance", o, guidance)
				}
			}
		})
	}
}

func TestActionRewriteRejectsMissingOrReassignedConditions(t *testing.T) {
	for _, mode := range []string{"missing", "unrelated", "multiple", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			text := "Render shared settings only when feature.ready is true."
			units := conversionUnits(text)
			a := conversionAction{ID: "A-scope", Quote: text, Conditions: []conversionEvidence{{Unit: units[0].ID, Quote: "only when feature.ready is true."}}, Reason: "Explicit rendering gate"}
			a.Ambiguous = mode == "ambiguous"
			result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G"}}}}
			ctx := context.WithValue(context.Background(), conversionQualificationsKey{}, conversionQualifications{units[0].ID: []conversionAction{a}})
			rewrites := 0
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					rewrites++
					if rewrites > 1 {
						feedback := "requires conditionIds"
						if mode == "ambiguous" {
							feedback = "has unresolved scope"
						}
						if !strings.Contains(prompt, feedback) || !strings.Contains(prompt, a.ID) || !strings.Contains(prompt, units[0].ID) {
							t.Fatal("retry lost the action-specific validation feedback", mode)
						}
					}
					raw, _ := identityConversionRefinement(prompt)
					var response conversionRewrites
					_ = json.Unmarshal(raw, &response)
					for id, r := range response.ByGuidance {
						if mode == "missing" {
							r.ConditionIDs = []string{}
						} else if mode == "unrelated" {
							r.ConditionIDs = []string{"C-unrelated"}
						} else if mode == "multiple" {
							r.Instructions = []string{text, text}
						}
						response.ByGuidance[id] = r
					}
					return json.Marshal(response)
				}
				return identityReviewForResult(result)
			}
			_, guidance := refineConversionRules(ctx, "codex", &result, nil, []Guidance{{ID: "G", Text: text}}, model)
			if rewrites != 2 || len(guidance) != 0 || result.Requirements[0].Outcome != "not_processed" {
				t.Fatal("condition assignment changed silently", guidance, result)
			}
		})
	}
}

func TestActionRepairRediscoversOmittedBoundaryAndPreservesIndependentAction(t *testing.T) {
	for _, failure := range []string{"", "process", "row"} {
		t.Run("failure="+failure, func(t *testing.T) {
			text := "Configure items through shared.values. This setting does not attach the runtime.\n\nRedact credentials from logs."
			units := conversionUnits(text)
			result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G0"}}, {Unit: units[1].ID, Outcome: "guidance", Guidance: []string{"G1"}}}}
			qualifications, reviews := 0, 0
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionQualificationContract) {
					qualifications++
					if qualifications > 1 && failure == "process" {
						return nil, errors.New("agent_failed")
					}
					first := qualificationRow{Unit: units[0].ID, Actions: []conversionAction{{Quote: "Configure items through shared.values.", Conditions: []conversionEvidence{}, Reason: "Configuration action"}}}
					rows := []qualificationRow{first}
					if qualifications == 1 {
						rows = append(rows, qualificationRow{Unit: units[1].ID, Actions: []conversionAction{{Quote: units[1].Text, Conditions: []conversionEvidence{}, Reason: "Independent privacy requirement"}}})
					} else {
						rows[0].Actions = append(rows[0].Actions, conversionAction{Quote: "This setting does not attach the runtime.", Conditions: []conversionEvidence{}, Reason: "Adopted scope boundary"})
						if failure == "row" {
							rows[0].Actions[0].Quote = "invented source quotation"
						}
						if !strings.Contains(prompt, `"targetUnits"`) {
							t.Fatal("repair must target affected units while retaining full source")
						}
						if !strings.Contains(prompt, "The separate runtime attachment boundary was omitted.") {
							t.Fatal("source recheck lost the verified review question")
						}
					}
					return json.Marshal(map[string]any{"units": rows})
				}
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					raw, _ := identityConversionRefinement(prompt)
					return raw, nil
				}
				reviews++
				if reviews == 1 {
					return json.Marshal(conversionReview{ReviewedUnits: []string{units[0].ID, units[1].ID}, Findings: []conversionReviewFinding{{Unit: units[0].ID, Kind: "omission", Reason: "The separate runtime attachment boundary was omitted.", Evidence: []conversionEvidence{{Unit: units[0].ID, Quote: "This setting does not attach the runtime."}}}}})
				}
				return identityReviewForResult(result)
			}
			ctx, ok := loadConversionQualifications(context.Background(), "codex", &result, model)
			if !ok {
				t.Fatal(result)
			}
			_, actual := refineConversionRules(ctx, "codex", &result, nil, []Guidance{{ID: "G0", Text: units[0].Text}, {ID: "G1", Text: units[1].Text}}, model)
			if failure != "" {
				if len(actual) != 1 || actual[0].Text != units[1].Text || result.Requirements[0].Outcome != "not_processed" {
					t.Fatal(actual, result.Requirements)
				}
			} else {
				if len(actual) != 3 || reviews != 2 || !strings.Contains(actual[1].Text, "does not attach") {
					t.Fatal(actual, reviews, result.Requirements)
				}
			}
		})
	}
}

func TestAdoptedActionCannotBeDroppedAsInformational(t *testing.T) {
	units := conversionUnits("Map service.version from imageTag.")
	action := conversionAction{ID: "mapping", Quote: units[0].Text, Conditions: []conversionEvidence{}}
	result := Conversion{Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G"}}}}
	ctx := context.WithValue(context.Background(), conversionQualificationsKey{}, conversionQualifications{units[0].ID: {action}})
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			calls++
			entry := conversionRewrite{ConditionIDs: []string{}, Status: "clear", Instructions: []string{units[0].Text}, Reason: "Preserve the required mapping", Evidence: []conversionEvidence{{Unit: units[0].ID, Quote: units[0].Text}}, MissingSources: []string{}}
			if calls == 1 {
				entry.Status, entry.Instructions = "informational", []string{}
			} else if !strings.Contains(prompt, "Another instruction covering a similar topic does not permit dropping this action") {
				t.Fatal("retry did not identify the dropped requirement")
			}
			return json.Marshal(map[string]any{"byGuidance": map[string]any{action.ID: map[string]any{
				"conditionIds": []string{}, "status": entry.Status, "instructions": entry.Instructions,
				"reason": entry.Reason, "evidence": entry.Evidence, "missingSources": entry.MissingSources,
			}}})
		}
		return identityReviewForResult(result)
	}
	_, guidance := refineConversionRules(ctx, "codex", &result, nil, []Guidance{{ID: "G", Text: units[0].Text}}, model)
	if calls != 2 || len(guidance) != 1 || guidance[0].Text != units[0].Text || result.Requirements[0].Outcome != "guidance" {
		t.Fatal("adopted mapping disappeared", calls, guidance, result.Requirements)
	}
}

func TestSemanticRepairsAreTargetedAndBounded(t *testing.T) {
	for _, permanent := range []bool{false, true} {
		t.Run(fmt.Sprint(permanent), func(t *testing.T) {
			units := conversionUnits("Render privacy tags.\n\nNever log secrets.")
			result := Conversion{Units: units}
			guidance := []Guidance{}
			for i, u := range units {
				id := fmt.Sprintf("G%d", i)
				result.Requirements = append(result.Requirements, RequirementOutcome{Unit: u.ID, Outcome: "guidance", Guidance: []string{id}})
				guidance = append(guidance, Guidance{ID: id, Text: u.Text})
			}
			reviews, rewrites, independent := 0, 0, 0
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionQualificationContract) {
					var input struct {
						Targets map[string]bool `json:"targetUnits"`
					}
					_ = json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionQualificationContract)), &input)
					rows := []qualificationRow{}
					for _, u := range units {
						if input.Targets == nil || input.Targets[u.ID] {
							rows = append(rows, qualificationRow{Unit: u.ID, Actions: []conversionAction{{Quote: u.Text, Conditions: []conversionEvidence{}, Reason: "Explicit requirement"}}})
						}
					}
					return json.Marshal(map[string]any{"units": rows})
				}
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					rewrites++
					raw, _ := identityConversionRefinement(prompt)
					var wire map[string]any
					_ = json.Unmarshal(raw, &wire)
					for _, v := range wire["byGuidance"].(map[string]any) {
						entry := v.(map[string]any)
						text := entry["instructions"].([]any)[0].(string)
						if text == units[1].Text {
							independent++
						}
						if text == units[0].Text && (permanent || rewrites <= 2) {
							entry["instructions"] = []string{"Render tags."}
						}
					}
					return json.Marshal(wire)
				}
				reviews++
				findings := []conversionReviewFinding{}
				if permanent || reviews <= 2 {
					findings = append(findings, conversionReviewFinding{Unit: units[0].ID, Kind: "omission", Reason: "The privacy qualification is missing.", Evidence: []conversionEvidence{{Unit: units[0].ID, Quote: units[0].Text}}})
				}
				return json.Marshal(conversionReview{ReviewedUnits: []string{units[0].ID, units[1].ID}, Findings: findings})
			}
			ctx, ok := loadConversionQualifications(context.Background(), "codex", &result, model)
			if !ok {
				t.Fatal(result)
			}
			_, next := refineConversionRules(ctx, "codex", &result, nil, guidance, model)
			if independent != 1 {
				t.Fatal("repair repeated unrelated work", independent)
			}
			if permanent {
				if reviews != maxConversionRepairRounds+1 || len(next) != 1 || result.Requirements[0].Outcome != "not_processed" {
					t.Fatal(reviews, next, result.Requirements)
				}
			} else if reviews != 3 || len(next) != 2 || next[0].Text != units[0].Text {
				t.Fatal("a second targeted repair did not recover the requirement", reviews, next)
			}
		})
	}
}

func TestConfirmedConflictSurvivesAdditionalRepairsAndEmptyReview(t *testing.T) {
	units := conversionUnits("Set mode to A.\n\nSet mode to B.\n\nRedact secrets.")
	result := Conversion{Units: units}
	guidance := []Guidance{}
	rewrites := map[string]conversionRewrite{}
	for i, u := range units {
		id := fmt.Sprintf("G%d", i)
		result.Requirements = append(result.Requirements, RequirementOutcome{Unit: u.ID, Outcome: "guidance", Guidance: []string{id}, GuidanceSources: map[string]SourceExcerpt{id: {}}})
		guidance = append(guidance, Guidance{ID: id, Text: u.Text})
		rewrites[id] = conversionRewrite{Status: "clear", Instructions: []string{u.Text}}
	}
	confirmed := map[string]conversionReviewFinding{}
	for _, u := range units[:2] {
		confirmed[u.ID] = conversionReviewFinding{Unit: u.ID, Kind: "conflict", Reason: "Which incompatible mode applies?", ConflictingUnits: []string{units[0].ID, units[1].ID}, Evidence: []conversionEvidence{{Unit: units[0].ID, Quote: units[0].Text}, {Unit: units[1].ID, Quote: units[1].Text}}}
	}
	omission := conversionReviewFinding{Unit: units[2].ID, Kind: "omission", Reason: "Preserve redaction.", Evidence: []conversionEvidence{{Unit: units[2].ID, Quote: units[2].Text}}}
	ctx := context.WithValue(context.Background(), conversionRepairKey{}, conversionRepair{Round: 1, Rewrites: rewrites, Units: map[string]bool{units[2].ID: true}, Findings: []conversionReviewFinding{omission}, ConfirmedConflicts: confirmed})
	reviews := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
		reviews++
		findings := []conversionReviewFinding{}
		if reviews == 1 {
			findings = append(findings, omission)
		}
		return json.Marshal(conversionReview{ReviewedUnits: []string{units[0].ID, units[1].ID, units[2].ID}, Findings: findings})
	}
	_, next := refineConversionRules(ctx, "codex", &result, nil, guidance, model)
	if reviews != 2 || len(next) != 1 || next[0].Text != units[2].Text || result.Requirements[0].Outcome != "ambiguous" || result.Requirements[1].Outcome != "ambiguous" {
		t.Fatal("a later review erased a confirmed conflict", reviews, next, result.Requirements)
	}
}

func TestQualificationRowFailureRetriesOnlyItsUnitAndKeepsOtherActions(t *testing.T) {
	for _, recoverRow := range []bool{false, true} {
		t.Run(fmt.Sprint(recoverRow), func(t *testing.T) {
			paragraphs := []string{}
			for i := 0; i < 13; i++ {
				paragraphs = append(paragraphs, fmt.Sprintf("Preserve configuration field %d.", i))
			}
			text := strings.Join(paragraphs, "\n\n")
			units := conversionUnits(text)
			result := Conversion{Original: text, Units: units}
			guidance := []Guidance{}
			for i, u := range units {
				id := fmt.Sprintf("G%d", i)
				guidance = append(guidance, Guidance{ID: id, Text: u.Text})
				result.Requirements = append(result.Requirements, RequirementOutcome{Unit: u.ID, Outcome: "guidance", Guidance: []string{id}})
			}
			calls := 0
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionQualificationContract) {
					calls++
					var input struct {
						Targets map[string]bool `json:"targetUnits"`
					}
					_ = json.NewDecoder(strings.NewReader(strings.TrimPrefix(prompt, conversionQualificationContract))).Decode(&input)
					if calls > 1 && (len(input.Targets) != 1 || !input.Targets[units[3].ID]) {
						t.Fatal("retried healthy units", input.Targets)
					}
					rows := []qualificationRow{}
					for i, u := range units {
						if input.Targets != nil && !input.Targets[u.ID] {
							continue
						}
						quote := u.Text
						if i == 3 && (calls == 1 || !recoverRow) {
							quote = "Invented unrelated source quotation."
						}
						rows = append(rows, qualificationRow{Unit: u.ID, Actions: []conversionAction{{Quote: quote, Conditions: []conversionEvidence{}, Reason: "Source action"}}})
					}
					return json.Marshal(map[string]any{"units": rows})
				}
				raw, _ := identityConversionRefinement(prompt)
				return raw, nil
			}
			ctx, ok := loadConversionQualifications(context.Background(), "codex", &result, model)
			if !ok || calls != 2 {
				t.Fatal(ok, calls)
			}
			_, actual := refineConversionRules(ctx, "codex", &result, nil, guidance, model)
			want := 12
			if recoverRow {
				want = 13
			}
			if len(actual) != want {
				t.Fatal("one bad row discarded unrelated work", len(actual), result.Requirements)
			}
			if !recoverRow && result.Requirements[3].Outcome != "not_processed" {
				t.Fatal("bad quotation escaped", result.Requirements[3])
			}
		})
	}
}

func TestActionQuoteRetryCanUseTheExactObjectOfASharedVerb(t *testing.T) {
	const text = "For the collector, use `delivery.count` for volume and `delivery.time` for latency."
	const second = "`delivery.time` for latency."
	unit := conversionUnits(text)[0]
	result := Conversion{Original: text, Units: []SourceUnit{unit}}
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		calls++
		quote := "use " + second
		if calls == 2 {
			var input struct {
				Issues map[string]string `json:"sourceIssues"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionQualificationContract)), &input); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(input.Issues[unit.ID], second) {
				t.Fatalf("retry needs the verbatim source substring: %+v", input.Issues)
			}
			quote = second
		}
		condition := []conversionEvidence{{Unit: unit.ID, Quote: "For the collector"}}
		row := qualificationRow{Unit: unit.ID, Actions: []conversionAction{
			{Quote: "use `delivery.count` for volume", Conditions: condition, Reason: "Volume"},
			{Quote: quote, Conditions: condition, Reason: "Latency"},
		}}
		return json.Marshal(map[string]any{"units": []qualificationRow{row}})
	}
	ctx, ok := loadConversionQualifications(context.Background(), "codex", &result, model)
	if !ok || calls != 2 {
		t.Fatal(ok, calls)
	}
	qualifications := ctx.Value(conversionQualificationsKey{}).(conversionQualifications)
	actions := qualifications[unit.ID]
	if len(actions) != 2 || actions[1].Quote != second || len(actions[1].Conditions) != 1 ||
		actions[1].Conditions[0].Quote != "For the collector" {
		t.Fatalf("shared verb recovery lost a requirement or its condition: %+v", actions)
	}
}

func TestQualifiedDuplicateNameCannotLeaveAnUnconditionalTypedCheck(t *testing.T) {
	text := "Define request.elapsed as a duration metric. Record request.elapsed only for public endpoints."
	units := conversionUnits(text)
	actions := conversionQualifications{units[0].ID: {
		{ID: "definition", Quote: "Define request.elapsed as a duration metric.", Conditions: []conversionEvidence{}},
		{ID: "qualified", Quote: "Record request.elapsed only for public endpoints.", Conditions: []conversionEvidence{{Unit: units[0].ID, Quote: "only for public endpoints"}}},
	}}
	result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "mapped", Rules: []string{"METRIC"}}}}
	rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{json.RawMessage(`{"id":"METRIC","check":{"name":"request.elapsed","type":"metric.required"}}`)}, nil, actions)
	if len(rules) != 0 || len(guidance) != 2 || result.Requirements[0].Outcome != "guidance" {
		t.Fatal("an unqualified definition hid the qualified requirement", rules, guidance, result.Requirements)
	}
	row := qualificationRow{Unit: units[0].ID, Actions: []conversionAction{
		{Quote: text, Conditions: []conversionEvidence{}, Reason: "First action"},
		{Quote: text, Conditions: []conversionEvidence{}, Reason: "Second action with the same quote"},
	}}
	if err := validateConversionActionRow(&row, map[string]SourceUnit{units[0].ID: units[0]}); err != nil || len(row.Actions) != 1 {
		t.Fatal("an identical action was not normalized", row, err)
	}
	row.Actions = append(row.Actions, row.Actions[0])
	row.Actions[1].Ambiguous = true
	if err := validateConversionActionRow(&row, map[string]SourceUnit{units[0].ID: units[0]}); err == nil {
		t.Fatal("inconsistent action IDs silently replaced an action")
	}
}

func TestOneCheckCanCoverMultipleQualifiedSpanAttributes(t *testing.T) {
	const source = "Every HTTP route must emit a server entry span in the success test case. The span must include `http.request.method` and `http.route`."
	raw := json.RawMessage(`{"id":"SPAN","appliesTo":"all_http_routes","cases":["success"],"check":{"type":"span.required","select":{"role":"entry"},"kind":"SERVER","attributes":{"http.request.method":{"present":true},"http.route":{"present":true}}}}`)
	for _, tc := range []struct {
		name      string
		condition string
		wantRules int
	}{
		{"supported case", "in the success test case", 1},
		{"narrower scope", "only on authenticated requests", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := source
			if tc.wantRules == 0 {
				text = strings.TrimSuffix(source, ".") + " " + tc.condition + "."
			}
			unit := conversionUnits(text)[0]
			conditions := []conversionEvidence{{Unit: unit.ID, Quote: "in the success test case"}}
			actions := conversionQualifications{unit.ID: {
				{ID: "entry", Quote: "Every HTTP route must emit a server entry span", Conditions: conditions},
				{ID: "method", Quote: "The span must include `http.request.method`", Conditions: conditions},
				{ID: "route", Quote: "`http.route`", Conditions: []conversionEvidence{{Unit: unit.ID, Quote: tc.condition}}},
			}}
			result := Conversion{Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "mapped", Rules: []string{"SPAN"}}}}
			rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, actions)
			if len(rules) != tc.wantRules {
				t.Fatalf("rules=%s, guidance=%+v, want %d checks", rules, guidance, tc.wantRules)
			}
		})
	}
}

func TestResourceRuleCoversSignalsThatShareAnAttributeClause(t *testing.T) {
	const first = "Every application must attach the string resource attribute `build.channel` to traces"
	const check = `{"id":"RESOURCE","appliesTo":"all_applications","cases":["success"],"check":{"type":"resource.attributes","signals":["traces","metrics"],"attributes":{"build.channel":{"type":"string"}}}}`
	for _, tc := range []struct {
		name, joint, condition  string
		wantRules, wantGuidance int
	}{
		{"shared requirement", " and ", "during the success test case", 1, 0},
		{"different clause", ". Collect ", "during the success test case", 1, 1},
		{"narrower condition", " and ", "only in staging", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unit := conversionUnits(first + tc.joint + "metrics " + tc.condition + ".")[0]
			actions := conversionQualifications{unit.ID: {
				{ID: "traces", Quote: first},
				{ID: "metrics", Quote: "metrics", Conditions: []conversionEvidence{{Unit: unit.ID, Quote: tc.condition}}},
			}}
			result := Conversion{Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "mapped", Rules: []string{"RESOURCE"}}}}
			rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{json.RawMessage(check)}, nil, actions)
			if len(rules) != tc.wantRules || len(guidance) != tc.wantGuidance {
				t.Fatalf("rules=%s, guidance=%+v, want %d checks and %d guidance", rules, guidance, tc.wantRules, tc.wantGuidance)
			}
		})
	}
}

func TestConversionRecoversExactChecksFromAnAdoptedMetricTable(t *testing.T) {
	const lead = "Every HTTP route must emit both metrics in the table below for the success test case."
	for _, tc := range []struct {
		name, lead, extraCondition string
		notesColumn                bool
		want                       int
	}{
		{"both metrics", lead, "", false, 2},
		{"restricted routes", strings.Replace(lead, "HTTP route", "authenticated HTTP route", 1), "", false, 0},
		{"qualified row", lead, "only in production", false, 0},
		{"row has notes", lead, "", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := "| Metric | Type | Unit |\n| --- | --- | --- |\n| worker.elapsed | Histogram | s |\n| worker.payload | Histogram | By |"
			if tc.notesColumn {
				table = "| Metric | Type | Unit | Notes |\n| --- | --- | --- | --- |\n| worker.elapsed | Histogram | s | only in staging |\n| worker.payload | Histogram | By | |"
			}
			source := tc.lead + "\n\n" + table
			if tc.extraCondition != "" {
				source += "\n\nApply worker.payload " + tc.extraCondition + "."
			}
			unit := conversionUnits(source)[0]
			second := []conversionEvidence{{Unit: unit.ID, Quote: tc.lead}}
			if tc.extraCondition != "" {
				conditionUnit := conversionUnits(source)[1]
				second = append(second, conversionEvidence{Unit: conditionUnit.ID, Quote: tc.extraCondition})
			}
			qualifications := conversionQualifications{unit.ID: {
				{ID: "elapsed", Quote: "| worker.elapsed | Histogram | s |", Conditions: []conversionEvidence{{Unit: unit.ID, Quote: tc.lead}}},
				{ID: "payload", Quote: "| worker.payload | Histogram | By |", Conditions: second},
			}}
			result := Conversion{
				Intent:       &DocumentIntent{Kind: "requirements"},
				Units:        []SourceUnit{unit},
				Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "guidance", Guidance: []string{"G"}}},
			}
			rules, guidance, _ := prepareConversionActions(&result, nil, []Guidance{{ID: "G", Text: source}}, qualifications)
			if len(rules) != tc.want {
				t.Fatalf("rules=%s, guidance=%+v, want %d checks", rules, guidance, tc.want)
			}
			if tc.want == 2 && (len(guidance) != 0 || !strings.Contains(string(rules[0]), `"unit":"s"`) ||
				!strings.Contains(string(rules[1]), `"unit":"By"`)) {
				t.Fatalf("exact metric row details did not survive: %s %+v", rules, guidance)
			}
		})
	}
}

func TestConversionRecoversASecondMetricWhenTheDraftOnlyMappedTheFirst(t *testing.T) {
	for _, tc := range []struct {
		name, scope              string
		exact, includeConditions bool
	}{
		{"existing exact fields", "all_http_routes", true, true},
		{"missing type and unit", "all_http_routes", false, true},
		{"wrong scope", "all_applications", true, true},
		{"wrong scope with scope in table only", "all_applications", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConversionRecoversASecondMetric(t, tc.scope, tc.exact, tc.includeConditions)
		})
	}
}

func testConversionRecoversASecondMetric(t *testing.T, scope string, exact, includeConditions bool) {
	t.Helper()
	const lead = "Every HTTP route must emit both metrics in the table below for the success test case."
	source := lead + "\n\n| Metric | Type | Unit |\n| --- | --- | --- |\n| work.elapsed | Histogram | s |\n| work.payload | Histogram | By |"
	unit := conversionUnits(source)[0]
	conditions := []conversionEvidence{}
	if includeConditions {
		conditions = append(conditions, conversionEvidence{Unit: unit.ID, Quote: lead})
	}
	qualifications := conversionQualifications{unit.ID: {
		{Quote: "| work.elapsed | Histogram | s |", Conditions: conditions, Reason: "Required duration metric."},
		{Quote: "| work.payload | Histogram | By |", Conditions: conditions, Reason: "Required payload metric."},
	}}
	// The agent returned the last table row as its first check.
	item := conversionUnitDraft{Unit: unit.ID, Outcome: "mapped", Reason: "Metric from table", Checks: []conversionCheckDraft{{
		AppliesTo: scope, Cases: []string{"success"},
		Check: map[string]any{"type": "metric.required", "name": "work.payload", "dataType": "histogram", "unit": "By"},
	}}}
	if !exact {
		delete(item.Checks[0].Check, "dataType")
		delete(item.Checks[0].Check, "unit")
	}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		switch {
		case strings.HasPrefix(prompt, conversionIntentContract):
			return json.Marshal(DocumentIntent{Kind: "requirements", Reason: "The policy requires both metrics.", Evidence: []string{lead}})
		case strings.HasPrefix(prompt, conversionQualificationContract):
			return json.Marshal(map[string]any{"units": []qualificationRow{{Unit: unit.ID, Actions: qualifications[unit.ID]}}})
		case strings.HasPrefix(prompt, conversionContract):
			return json.Marshal(conversionDraft{ByUnit: map[string]conversionUnitDraft{unit.ID: {
				Outcome: item.Outcome, Reason: item.Reason, Checks: item.Checks,
			}}})
		default:
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
	}
	result, err := Convert(context.Background(), "codex", SourceDocument{Content: source}, model)
	if err != nil {
		t.Fatal(err)
	}
	file, err := Validate([]byte(result.YAML))
	if err != nil {
		t.Fatal(err, result.Requirements, result.Attempts)
	}
	if len(file.Rules) != 2 || len(file.Guidance) != 0 || file.Rules[0].ID == file.Rules[1].ID {
		t.Fatal("expected two distinct executable checks", result.YAML)
	}
	wantUnit := map[string]string{"work.elapsed": "s", "work.payload": "By"}
	for _, rule := range file.Rules {
		if rule.AppliesTo != "all_http_routes" || rule.Check["unit"] != wantUnit[fmt.Sprint(rule.Check["name"])] || rule.Check["dataType"] != "histogram" {
			t.Fatal("metric does not match its table row", rule)
		}
	}
}

func TestConversionKeepsCounterInstrumentSeparateFromEmittedShape(t *testing.T) {
	const lead = "Every application must emit both metrics in the table below for the success test case."
	source := lead + "\n\n| Metric | Instrument type | Unit |\n| --- | --- | --- |\n| work.active | UpDownCounter | {request} |\n| work.bytes | Sum | By |"
	unit := conversionUnits(source)[0]
	conditions := []conversionEvidence{{Unit: unit.ID, Quote: lead}}
	actions := []conversionAction{
		{ID: "active", Quote: "| work.active | UpDownCounter | {request} |", Conditions: conditions},
		{ID: "bytes", Quote: "| work.bytes | Sum | By |", Conditions: conditions},
	}
	result := Conversion{
		Intent:       &DocumentIntent{Kind: "requirements"},
		Units:        []SourceUnit{unit},
		Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "guidance", Guidance: []string{"G"}}},
	}
	rules, guidance, _ := prepareConversionActions(&result, nil, []Guidance{{ID: "G", Text: source}}, conversionQualifications{unit.ID: actions})
	if len(rules) != 2 || len(guidance) != 1 || !strings.Contains(guidance[0].Text, "UpDownCounter") {
		t.Fatalf("expected both named checks plus the instrument requirement: %s %+v", rules, guidance)
	}
	var active Rule
	if err := json.Unmarshal(rules[0], &active); err != nil {
		t.Fatal(err)
	}
	if active.Check["name"] != "work.active" || active.Check["unit"] != "{request}" ||
		active.Check["dataType"] != nil || active.Check["monotonic"] != nil || active.Check["temporality"] != nil {
		t.Fatal("SDK instrument type was treated as an OTLP export constraint", active)
	}
	export := map[string]any{"type": "metric.required", "name": "work.active", "dataType": "sum"}
	kind := conversionMetricRowConflict(export, unit.MetricRows, unit.Text)
	if kind != "check.dataType" {
		t.Fatal("sum from another metric row supplied an unsupported export shape", kind)
	}
	if conflict := conversionMetricRowConflict(export, unit.MetricRows, "`work.active` must be exported as a non-monotonic sum."); conflict != "" {
		t.Fatal("an explicitly stated export shape was rejected", conflict)
	}
}

func TestAdoptedMetricTableLeadMatchesExpressibleScope(t *testing.T) {
	const lead = "Every HTTP route must emit the metric defined in the adopted OpenTelemetry table below for the success test case."
	raw := json.RawMessage(`{"id":"METRIC","appliesTo":"all_http_routes","cases":["success"],"check":{"name":"request.size","type":"metric.required","dataType":"histogram","unit":"By"}}`)
	for _, tc := range []struct {
		name, lead string
		wantRules  int
	}{
		{"all routes", lead, 1},
		{"subset of routes", strings.Replace(lead, "Every HTTP route", "Every authenticated HTTP route", 1), 0},
		{"exception", strings.Replace(lead, " for the success", " except health checks for the success", 1), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unit := conversionUnits(tc.lead + "\n\n| Metric | Type | Unit |\n| --- | --- | --- |\n| request.size | Histogram | By |")[0]
			actions := conversionQualifications{unit.ID: {
				{ID: "metric", Quote: "| request.size | Histogram | By |", Conditions: []conversionEvidence{{Unit: unit.ID, Quote: tc.lead}}},
			}}
			result := Conversion{Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "mapped", Rules: []string{"METRIC"}}}}
			rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, actions)
			if len(rules) != tc.wantRules {
				t.Fatalf("rules=%s, guidance=%+v, want %d checks", rules, guidance, tc.wantRules)
			}
		})
	}
}

func TestRepeatedConditionsAndActionQuotesAreNormalizedWithoutLosingScope(t *testing.T) {
	units := conversionUnits("Only in production, when collection is enabled, record org.elapsed.")
	a := conversionAction{Quote: "record org.elapsed.", Reason: "Duration requirement", Conditions: []conversionEvidence{{Unit: units[0].ID, Quote: "Only in production"}, {Unit: units[0].ID, Quote: "when collection is enabled"}, {Unit: units[0].ID, Quote: "Only in production"}}}
	b := a
	b.Conditions = []conversionEvidence{a.Conditions[1], a.Conditions[0]}
	row := qualificationRow{Unit: units[0].ID, Actions: []conversionAction{a, b}}
	if err := validateConversionActionRow(&row, map[string]SourceUnit{units[0].ID: units[0]}); err != nil || len(row.Actions) != 1 || len(row.Actions[0].Conditions) != 2 {
		t.Fatal("identical conjunctive conditions were lost or rejected", row, err)
	}
	result := Conversion{Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G"}}}}
	ctx := context.WithValue(context.Background(), conversionQualificationsKey{}, conversionQualifications{units[0].ID: row.Actions})
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			raw, _ := identityConversionRefinement(prompt)
			var wire map[string]any
			_ = json.Unmarshal(raw, &wire)
			for _, v := range wire["byGuidance"].(map[string]any) {
				entry := v.(map[string]any)
				ids := entry["conditionIds"].([]any)
				entry["conditionIds"] = []any{ids[1], ids[0], ids[1]}
			}
			return json.Marshal(wire)
		}
		return identityReviewForResult(result)
	}
	_, guidance := refineConversionRules(ctx, "codex", &result, nil, []Guidance{{ID: "G", Text: units[0].Text}}, model)
	if len(guidance) != 1 || !strings.Contains(guidance[0].Text, "Only in production") || !strings.Contains(guidance[0].Text, "when collection is enabled") {
		t.Fatal("equivalent ID ordering changed the requirement", guidance, result.Requirements)
	}
}

func TestConversionRewriteFailureKeepsReasonAcrossOtherUnitRepair(t *testing.T) {
	result := Conversion{Requirements: []RequirementOutcome{}}
	guidance := []Guidance{}
	for i := 0; i < 13; i++ {
		id, text := fmt.Sprintf("u-%d", i), fmt.Sprintf("Preserve configuration key %d.", i)
		result.Units = append(result.Units, SourceUnit{ID: id, Text: text})
		result.Requirements = append(result.Requirements, RequirementOutcome{Unit: id, Outcome: "guidance", Rules: []string{}, Guidance: []string{id}, GuidanceSources: map[string]SourceExcerpt{id: {}}})
		guidance = append(guidance, Guidance{ID: id, Text: text})
	}
	reviews := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionRewriteContract) {
			var input struct {
				Guidance []Guidance `json:"guidance"`
			}
			_ = json.Unmarshal([]byte(strings.TrimPrefix(prompt, conversionRewriteContract)), &input)
			if input.Guidance[0].ID == "u-6" {
				return nil, errors.New("agent_failed:unavailable")
			}
		}
		if strings.HasPrefix(prompt, conversionReviewContract) {
			reviews++
			if reviews == 1 {
				ids := []string{}
				for _, u := range result.Units {
					ids = append(ids, u.ID)
				}
				return json.Marshal(conversionReview{ReviewedUnits: ids, Findings: []conversionReviewFinding{{Unit: "u-0", Kind: "omission", Reason: "Preserve the required configuration key", Evidence: []conversionEvidence{{Unit: "u-0", Quote: result.Units[0].Text}}}}})
			}
		}
		raw, _ := identityConversionRefinement(prompt)
		return raw, nil
	}
	_, kept := refineConversionRules(context.Background(), "codex", &result, nil, guidance, model)
	if reviews != 2 || len(kept) != 7 {
		t.Fatalf("review=%d kept=%d", reviews, len(kept))
	}
	for i := 6; i < 12; i++ {
		outcome := result.Requirements[i]
		if outcome.Outcome != "not_processed" || !strings.Contains(outcome.Reason, "agent_failed:unavailable") || len(outcome.Rules)+len(outcome.Guidance) != 0 {
			t.Fatalf("repair lost the earlier conversion failure: %+v", outcome)
		}
	}
}

func TestTypedChecksKeepExplicitTestCasesWithoutBroadeningOtherConditions(t *testing.T) {
	for _, tt := range []struct {
		name      string
		condition string
		cases     []string
		ambiguous bool
		keep      bool
	}{
		{"success", "during the success test case", []string{"success"}, false, true},
		{"error", "in the error case", []string{"error"}, false, true},
		{"broader cases", "during the success test case", []string{"success", "error"}, false, false},
		{"different case", "during the success test case", []string{"error"}, false, false},
		{"missing cases", "during the success test case", nil, false, false},
		{"population", "only for production applications", []string{"success"}, false, false},
		{"case with gate", "during the success test case when tracing is enabled", []string{"success"}, false, false},
		{"ambiguous", "during the success test case", []string{"success"}, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text := "Record request.elapsed as a histogram " + tt.condition + "."
			units := conversionUnits(text)
			actions := conversionQualifications{units[0].ID: {{ID: "action", Quote: text,
				Conditions: []conversionEvidence{{Unit: units[0].ID, Quote: tt.condition}}, Ambiguous: tt.ambiguous}}}
			result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "mapped", Rules: []string{"METRIC"}}}}
			raw, err := json.Marshal(Rule{ID: "METRIC", Cases: tt.cases, Check: map[string]any{"name": "request.elapsed", "type": "metric.required"}})
			if err != nil {
				t.Fatal(err)
			}
			rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, actions)
			if tt.keep {
				if len(rules) != 1 || len(guidance) != 0 {
					t.Fatal("lost an exactly represented test case", rules, guidance)
				}
			} else if len(rules) != 0 || len(guidance) != 1 {
				t.Fatal("broadened an unrepresented qualification", rules, guidance)
			}
		})
	}
}

func TestTypedPresenceKeepsUncoveredObligationsForReview(t *testing.T) {
	text := "Include service.instance.id with a unique, stable value for each replica."
	units := conversionUnits(text)
	result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{{Unit: units[0].ID, Outcome: "partial", Rules: []string{"INSTANCE"}, Uncovered: []string{"unique and stable per replica"}}}}
	actions := conversionQualifications{units[0].ID: {{ID: "instance", Quote: text, Conditions: []conversionEvidence{}}}}
	raw := json.RawMessage(`{"id":"INSTANCE","check":{"type":"resource.attributes","attributes":{"service.instance.id":{"present":true}}}}`)
	rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, actions)
	if len(rules) != 1 || len(guidance) != 1 || guidance[0].Text != text || result.Requirements[0].Outcome != "partial" {
		t.Fatalf("presence hid the remaining obligation: %s, %+v, %+v", rules, guidance, result.Requirements)
	}
}

func TestSharedTypedRuleSurvivesAnotherOutcomesQualification(t *testing.T) {
	text := "Record request.elapsed as a duration metric.\n\nFor public endpoints only, record request.elapsed."
	units := conversionUnits(text)
	result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{
		{Unit: units[0].ID, Outcome: "mapped", Rules: []string{"METRIC"}},
		{Unit: units[1].ID, Outcome: "mapped", Rules: []string{"METRIC"}},
	}}
	actions := conversionQualifications{
		units[0].ID: {{ID: "general", Quote: units[0].Text, Conditions: []conversionEvidence{}}},
		units[1].ID: {{ID: "qualified", Quote: units[1].Text, Conditions: []conversionEvidence{{Unit: units[1].ID, Quote: "For public endpoints only"}}}},
	}
	raw := json.RawMessage(`{"id":"METRIC","check":{"name":"request.elapsed","type":"metric.required"}}`)
	rules, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, actions)
	if len(rules) != 1 || len(guidance) != 1 || len(result.Requirements[0].Rules) != 1 || len(result.Requirements[1].Rules) != 0 || result.Requirements[1].Outcome != "guidance" {
		t.Fatalf("shared rule lost or qualified clause broadened: %s, %+v, %+v", rules, guidance, result.Requirements)
	}
}

func TestConversionBoundaryFullyQualifiedGuidanceBudget(t *testing.T) {
	const condition = "Only for production applications."
	const overhead = len("\n\nApply with these source conditions:\n- " + condition)
	const budget = 4000 - overhead
	for _, tt := range []struct {
		name            string
		n               int
		embedded, retry bool
	}{
		{"overflow must retry without truncation", 4000, false, true},
		{"fully qualified exactly at schema limit", budget, false, false},
		{"condition already present at schema limit", 4000, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source := "Redact credentials before exporting logs. " + condition
			unit := conversionUnits(source)[0]
			action := conversionAction{ID: "G-ACTION", Quote: "Redact credentials before exporting logs.", Conditions: []conversionEvidence{{Unit: unit.ID, Quote: condition}}, Reason: "Explicit source condition"}
			result := Conversion{Original: source, Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "guidance", Guidance: []string{"G-OLD"}}}}
			ctx := context.WithValue(context.Background(), conversionQualificationsKey{}, conversionQualifications{unit.ID: []conversionAction{action}})
			rewrites := 0
			lastInstruction := ""
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.HasPrefix(prompt, conversionRewriteContract) {
					rewrites++
					n := tt.n
					if rewrites > 1 {
						n = budget
					}
					lastInstruction = strings.Repeat("x", n)
					if tt.embedded {
						lastInstruction = condition + strings.Repeat("x", n-len(condition))
					}
					return json.Marshal(conversionRewrites{ByGuidance: map[string]conversionRewrite{"G-ACTION": {ConditionIDs: conversionConditionIDs(action), Status: "clear", Instructions: []string{lastInstruction}, Reason: "Source-backed redaction obligation", Evidence: []conversionEvidence{{Unit: unit.ID, Quote: unit.Text}}, MissingSources: []string{}}}})
				}
				if strings.HasPrefix(prompt, conversionReviewContract) {
					return json.Marshal(conversionReview{ReviewedUnits: []string{unit.ID}, Findings: []conversionReviewFinding{}})
				}
				return nil, fmt.Errorf("unexpected phase")
			}
			_, got := refineConversionRules(ctx, "codex", &result, nil, []Guidance{{ID: "G-OLD", Text: unit.Text}}, model)
			if len(got) != 1 {
				t.Fatalf("lost clear instruction: %+v, %+v", got, result.Requirements)
			}
			// These assertions preserve the entire accepted rewrite AND the entire source condition.
			if len(got[0].Text) > 4000 || !strings.Contains(got[0].Text, lastInstruction) || !strings.Contains(got[0].Text, condition) {
				t.Fatalf("qualified text invalid or truncated: length=%d rewrites=%d", len(got[0].Text), rewrites)
			}
			if tt.retry && rewrites < 2 {
				t.Fatal("accepted overflowing fully qualified rewrite without retry")
			}
			renameConversionIDs(&result, nil, got)
			data, _ := json.Marshal(map[string]any{"apiVersion": CurrentAPIVersion, "scope": "organization", "rules": []Rule{}, "guidance": got})
			if _, err := Validate(data); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConversionBoundaryEntryRoleKeepsRepresentableCase(t *testing.T) {
	for _, tt := range []struct {
		name, condition string
		named, keep     bool
	}{
		{"role success", "during the success test case", false, true},
		{"named success control", "during the success test case", true, true},
		{"role unsupported population control", "only for production applications", false, false},
		{"named unsupported population control", "only for production applications", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			selector := map[string]any{"role": "entry"}
			text := "Every HTTP route requires an entry SERVER span " + tt.condition + "."
			if tt.named {
				selector = map[string]any{"name": "request.entry"}
				text = "Every HTTP route requires a SERVER span named request.entry " + tt.condition + "."
			}
			unit := conversionUnits(text)[0]
			action := conversionAction{ID: "G-SPAN", Quote: text, Conditions: []conversionEvidence{{Unit: unit.ID, Quote: tt.condition}}}
			result := Conversion{Original: text, Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "mapped", Rules: []string{"SPAN"}}}}
			raw, _ := json.Marshal(Rule{ID: "SPAN", Description: "Require the source-backed SERVER span", AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "span.required", "select": selector, "kind": "SERVER"}})
			got, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, conversionQualifications{unit.ID: []conversionAction{action}})
			if tt.keep {
				if len(got) != 1 || len(guidance) != 0 || len(result.Requirements[0].Rules) != 1 {
					t.Fatalf("lost supported typed check: %s %+v %+v", got, guidance, result.Requirements)
				}
			} else if len(got) != 0 || len(guidance) != 1 || !strings.Contains(guidance[0].Text, tt.condition) {
				t.Fatalf("broadened unsupported condition or lost guidance: %s %+v", got, guidance)
			}
		})
	}
}

func TestConversionKeepsTypedSpanAttributesUnderTheirTableLead(t *testing.T) {
	const lead = "Every HTTP route must emit a server entry span for the success test case with these required span attributes"
	const port = "| server.port | int | Required |"
	const address = "| server.address | string | Required |"
	for _, tc := range []struct {
		name, condition, scope, kind string
		matcher                      map[string]any
		want                         bool
	}{
		{"complete scope and types", lead, "all_http_routes", "SERVER", map[string]any{"type": "integer"}, true},
		{"wrong scope", lead, "all_applications", "SERVER", map[string]any{"type": "integer"}, false},
		{"wrong span kind", lead, "all_http_routes", "CLIENT", map[string]any{"type": "integer"}, false},
		{"presence omits type", lead, "all_http_routes", "SERVER", map[string]any{"present": true}, false},
		{"extra gate", lead + " when tracing is enabled", "all_http_routes", "SERVER", map[string]any{"type": "integer"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := tc.condition + ":\n\n| Key | Value Type | Requirement Level |\n| --- | --- | --- |\n" + port + "\n" + address
			unit := conversionUnits(source)[0]
			tableCondition := []conversionEvidence{{Unit: unit.ID, Quote: tc.condition}}
			actions := []conversionAction{
				{ID: "G-SPAN", Quote: "Every HTTP route must emit a server entry span", Conditions: []conversionEvidence{{Unit: unit.ID, Quote: "for the success test case"}}},
				{ID: "G-PORT", Quote: port, Conditions: tableCondition},
				{ID: "G-ADDRESS", Quote: address, Conditions: tableCondition},
			}
			result := Conversion{Original: source, Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, Outcome: "mapped", Rules: []string{"SPAN"}}}}
			raw, err := json.Marshal(Rule{ID: "SPAN", AppliesTo: tc.scope, Cases: []string{"success"}, Check: map[string]any{
				"type": "span.required", "select": map[string]any{"role": "entry"}, "kind": tc.kind,
				"attributes": map[string]any{"server.port": tc.matcher, "server.address": map[string]any{"type": "string"}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			got, guidance, _ := prepareConversionActions(&result, []json.RawMessage{raw}, nil, conversionQualifications{unit.ID: actions})
			if tc.want && (len(got) != 1 || len(guidance) != 0) {
				t.Fatalf("lost the typed attribute check, rules=%s guidance=%+v", got, guidance)
			}
			if !tc.want && (len(got) != 0 || len(guidance) != len(actions)) {
				t.Fatalf("broadened or lost the authored row requirements, rules=%s guidance=%+v", got, guidance)
			}
		})
	}
}
