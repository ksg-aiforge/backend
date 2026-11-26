package entities

import "time"

type QualificationState string
type QualificationVerdict string
type QualificationSelection string

const (
	QualificationAdmitted QualificationState = "admitted"
	QualificationExcluded QualificationState = "excluded"
	QualificationReview   QualificationState = "review"

	QualificationYes     QualificationVerdict = "yes"
	QualificationNo      QualificationVerdict = "no"
	QualificationUnknown QualificationVerdict = "unknown"

	QualificationNone        QualificationSelection = "none"
	QualificationPreliminary QualificationSelection = "preliminary"
	QualificationFull        QualificationSelection = "full"
)

const (
	QualificationSoftware   = "software_subject"
	QualificationNMC        = "nmc_limit"
	QualificationSubmission = "simplified_submission"
	QualificationSMB        = "smb_open"
)

type QualificationEvidence struct {
	Source  string `json:"source"`
	Version string `json:"version,omitempty"`
	LotID   string `json:"lotId,omitempty"`
	Quote   string `json:"quote,omitempty"`
}

type QualificationCheck struct {
	Code     string                  `json:"code"`
	Verdict  QualificationVerdict    `json:"verdict"`
	Note     string                  `json:"note"`
	Evidence []QualificationEvidence `json:"evidence,omitempty"`
}

type QualificationFacts struct {
	LotID            string
	Status           ProcurementStatus
	StatusConflict   bool
	MixedSubject     bool
	PriceAbsent      bool
	EvidenceComplete bool
	Conditions       [4]QualificationCheck
}

type QualificationAdmission struct {
	LotID      string                 `json:"lotId,omitempty"`
	State      QualificationState     `json:"state"`
	Reason     string                 `json:"reason"`
	Conditions []QualificationCheck   `json:"conditions"`
	Selection  QualificationSelection `json:"selection"`
}

type QualificationDocument struct {
	File   ProcurementFile
	Object *ProcurementObject
	State  string
}

type QualificationInput struct {
	Key             ProcurementKey
	Card            ProcurementCard
	CardVersion     string
	Documents       []QualificationDocument
	Version         string
	PipelineVersion string
	LeaseToken      string
	LeaseUntil      time.Time
	Attempts        int
}
