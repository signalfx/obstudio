package main

import (
	"encoding/json"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

type organizationAuditSection struct {
	Version       int                                    `json:"version,omitempty"`
	Discovery     *organizationSourceDiscovery           `json:"discovery,omitempty"`
	SourceReview  *organizationSourceReview              `json:"sourceReview,omitempty"`
	Coverage      []organizationSourceResult             `json:"coverage,omitempty"`
	RulesSource   *organizationrules.RulesSource         `json:"rulesSource,omitempty"`
	Title         string                                 `json:"title"`
	RulesHash     string                                 `json:"rulesHash"`
	CodeHash      string                                 `json:"codeHash"`
	Findings      []organizationFinding                  `json:"findings"`
	Guidance      []organizationrules.GuidanceAssessment `json:"guidance,omitempty"`
	AuditFindings []map[string]any                       `json:"auditFindings"`
}

type organizationFinding struct {
	Impact        string                               `json:"impact,omitempty"`
	AttributeGaps []string                             `json:"attributeGaps,omitempty"`
	Checks        []organizationFinding                `json:"checks,omitempty"`
	ID            string                               `json:"id"`
	RuleID        string                               `json:"ruleId"`
	Rule          organizationrules.Rule               `json:"rule"`
	Target        organizationrules.Target             `json:"target"`
	Case          string                               `json:"case"`
	Existing      json.RawMessage                      `json:"existingInstrumentation"`
	Gap           string                               `json:"gap"`
	Selected      bool                                 `json:"selected"`
	Status        string                               `json:"status"`
	GroupID       string                               `json:"groupId,omitempty"`
	Fix           string                               `json:"requiredFix,omitempty"`
	Evidence      []organizationrules.GuidanceEvidence `json:"evidence,omitempty"`
	Location      organizationrules.GuidanceEvidence   `json:"changeLocation,omitempty"`
}
