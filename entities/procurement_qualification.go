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
	Conflict bool                    `json:"-"`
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
	File   ProcurementFile    `json:"file"`
	Object *ProcurementObject `json:"object,omitempty"`
	State  string             `json:"state"`
}

type QualificationInput struct {
	Key             ProcurementKey          `json:"key"`
	Card            ProcurementCard         `json:"card"`
	CardVersion     string                  `json:"cardVersion"`
	Documents       []QualificationDocument `json:"documents"`
	Version         string                  `json:"-"`
	PipelineVersion string                  `json:"pipelineVersion"`
	LeaseToken      string                  `json:"-"`
	LeaseUntil      time.Time               `json:"-"`
	Attempts        int                     `json:"-"`
}
