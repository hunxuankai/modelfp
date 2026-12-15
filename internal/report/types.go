package report

import lmfpd "github.com/Ikaleio/dubias/sdk/go"

const SchemaVersion = "modelfp-report-v1"

type RunReport struct {
	SchemaVersion string         `json:"schema_version"`
	CreatedAt     string         `json:"created_at"`
	BuiltAt       string         `json:"built_at"`
	Targets       []TargetReport `json:"targets"`
}

type TargetReport struct {
	Tool        string          `json:"tool"`
	Name        string          `json:"name"`
	Profile     string          `json:"profile,omitempty"`
	Transport   string          `json:"transport,omitempty"`
	Model       string          `json:"model,omitempty"`
	Effort      string          `json:"effort,omitempty"`
	Samples     []SampleReport  `json:"samples"`
	Analysis    *lmfpd.Analysis `json:"analysis"`
	Error       string          `json:"error,omitempty"`
	ErrorGroups []ErrorGroup    `json:"error_groups,omitempty"`
	Warnings    []string        `json:"warnings,omitempty"`
}

type SampleReport struct {
	Index              int    `json:"index"`
	ChallengeID        string `json:"challenge_id,omitempty"`
	State              string `json:"state"`
	Text               string `json:"text"`
	RawText            string `json:"raw_text,omitempty"`
	Count              int    `json:"count"`
	ExpectedCount      int    `json:"expected_count"`
	FirstByteMs        *int64 `json:"first_byte_ms"`
	ElapsedMs          int64  `json:"elapsed_ms"`
	Error              string `json:"error,omitempty"`
	Transport          string `json:"transport,omitempty"`
	TransportSessionID string `json:"transport_session_id,omitempty"`
	TransportWarning   string `json:"transport_warning,omitempty"`
}

type SampleErrorDetail struct {
	SampleIndex int    `json:"sample_index"`
	Message     string `json:"message"`
}

type ErrorGroup struct {
	SampleIndices []int               `json:"sample_indices"`
	Summary       string              `json:"summary"`
	Details       []SampleErrorDetail `json:"details"`
}
