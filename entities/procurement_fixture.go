package entities

import "time"

// ProcurementFixtureRecord is the saved state necessary to render one admission unit.
type ProcurementFixtureRecord struct {
	Input      QualificationInput
	Admission  QualificationAdmission
	MatchRows  []MatchState
	Vendors    []string
	ObservedAt time.Time
}

type ProcurementFixtureSettings struct {
	QualificationVersion string
	Index                string
	MatchingPipeline     string
}
