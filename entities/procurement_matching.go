package entities

import (
	"encoding/json"
	"time"
)

type MatchKey struct {
	ProcurementKey

	Scope string

	Lot     string
	Version string
}
type MatchClaim struct {
	MatchKey

	Unit     string
	Token    string
	Until    time.Time
	Attempts int
	Input    json.RawMessage
}
type MatchUnit struct {
	ID    string
	Input json.RawMessage
}
type MatchState struct {
	RecordedAt time.Time       `db:"recorded_at" json:"recordedAt"`
	Unit       string          `db:"unit"        json:"unit"`
	Input      json.RawMessage `db:"input"       json:"input"`
	Output     json.RawMessage `db:"output"      json:"output,omitempty"`
	Reason     string          `db:"reason"      json:"reason,omitempty"`
	Done       bool            `db:"done"        json:"done"`
}
