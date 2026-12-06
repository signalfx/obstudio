package organizationrules

import "time"

type RulesSource struct {
	Provider          string    `json:"provider,omitempty"`
	DocumentHash      string    `json:"documentHash,omitempty"`
	DocumentVersion   int       `json:"documentVersion,omitempty"`
	ConversionVersion int       `json:"conversionVersion,omitempty"`
	Mode              string    `json:"mode"`
	URL               string    `json:"url,omitempty"`
	ETag              string    `json:"etag,omitempty"`
	LastModified      string    `json:"lastModified,omitempty"`
	Repository        string    `json:"repository,omitempty"`
	Branch            string    `json:"branch,omitempty"`
	Path              string    `json:"path"`
	RulesCommit       string    `json:"rulesCommit,omitempty"`
	FetchedAt         time.Time `json:"fetchedAt"`
}
