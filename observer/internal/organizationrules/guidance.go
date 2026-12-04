package organizationrules

import "time"

type GuidanceEvidence struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
}

type GuidanceAssessment struct {
	ID       string             `json:"id"`
	Text     string             `json:"text"`
	Review   string             `json:"review"`
	Status   string             `json:"status"`
	Reason   string             `json:"reason"`
	Evidence []GuidanceEvidence `json:"evidence"`
	Bindings Bindings           `json:"bindings"`
	Attempts []GuidanceAttempt  `json:"attempts,omitempty"`
}

type GuidanceAttempt struct {
	Status   string             `json:"status"`
	Reason   string             `json:"reason"`
	Evidence []GuidanceEvidence `json:"evidence"`
	Bindings Bindings           `json:"bindings"`
	At       time.Time          `json:"at"`
}
