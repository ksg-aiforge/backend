package entities

import (
	"slices"
	"time"
)

type QualificationState string
type QualificationVerdict string
type QualificationSelection string
type QualificationReasonCode string
type QualificationEvaluationState string
type QualificationSubjectPath string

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

const (
	QualificationEvaluationCurrent QualificationEvaluationState = "current"
	QualificationEvaluationPending QualificationEvaluationState = "pending"
)

const (
	QualificationSubjectFirst        QualificationSubjectPath = "subject-first"
	QualificationSubjectFallback     QualificationSubjectPath = "subject-first-fallback"
	QualificationSubjectCanaryCommon QualificationSubjectPath = "canary-common"
)

// IsCanary reports whether the result went through the cascade (historical names: IsCanary,
// QualificationSubjectCanaryCommon; to be renamed in a separate commit).
func (p QualificationSubjectPath) IsCanary() bool {
	return p == QualificationSubjectFirst || p == QualificationSubjectFallback || p == QualificationSubjectCanaryCommon
}

const (
	QualificationMissingEvidence     QualificationReasonCode = "missing_evidence"
	QualificationConflictingEvidence QualificationReasonCode = "conflicting_evidence"
	QualificationIncompleteSource    QualificationReasonCode = "incomplete_source"
	QualificationTruncatedEvidence   QualificationReasonCode = "truncated_evidence"
	QualificationModelError          QualificationReasonCode = "model_error"
	QualificationUnverifiedFinding   QualificationReasonCode = "unverified_finding"
	QualificationNotEvaluated        QualificationReasonCode = "not_evaluated"
	QualificationPendingCard         QualificationReasonCode = "pending_card"
	QualificationPendingDocuments    QualificationReasonCode = "pending_documents"
	QualificationPriceAbsent         QualificationReasonCode = "price_absent"
	QualificationLegacyReason        QualificationReasonCode = "legacy_unspecified"
)

type QualificationEvidence struct {
	Source  string `json:"source"`
	Version string `json:"version,omitempty"`
	LotID   string `json:"lotId,omitempty"`
	FileID  string `json:"fileId,omitempty"`
	Quote   string `json:"quote,omitempty"`
}

type QualificationCheck struct {
	Code       string                  `json:"code"`
	Verdict    QualificationVerdict    `json:"verdict"`
	Note       string                  `json:"note"`
	ReasonCode QualificationReasonCode `json:"reasonCode,omitempty"`
	Evidence   []QualificationEvidence `json:"evidence,omitempty"`
	Conflict   bool                    `json:"-"`

	// Path is the cascade path the stored subject result went through.
	Path           QualificationSubjectPath `json:"subjectPath,omitempty"`
	SubjectVersion string                   `json:"subjectVersion,omitempty"`
}

type QualificationFacts struct {
	LotID            string
	Status           ProcurementStatus
	MixedSubject     bool
	PriceAbsent      bool
	EvidenceComplete bool
	Conditions       [4]QualificationCheck
}

type QualificationAdmission struct {
	LotID             string                       `json:"lotId,omitempty"`
	State             QualificationState           `json:"state"`
	Reason            string                       `json:"reason"`
	Conditions        []QualificationCheck         `json:"conditions"`
	EvaluationState   QualificationEvaluationState `json:"evaluationState,omitempty"`
	Selection         QualificationSelection       `json:"selection"`
	NeedsReview       bool                         `json:"needsReview,omitempty"`
	PriorityPenalty   int                          `json:"priorityPenalty,omitempty"`
	ComplexSubmission bool                         `json:"complexSubmission,omitempty"`
	ReviewReasons     []string                     `json:"reviewReasons,omitempty"`
}

type QualificationDocument struct {
	SharedAcrossLots bool               `json:"-"`
	File             ProcurementFile    `json:"file"`
	Object           *ProcurementObject `json:"object,omitempty"`
	State            string             `json:"state"`
}

type QualificationInput struct {
	Key                ProcurementKey          `json:"key"`
	Card               ProcurementCard         `json:"card"`
	CardVersion        string                  `json:"cardVersion"`
	CardChanged        bool                    `json:"-"`
	CardUnavailable    bool                    `json:"cardUnavailable,omitempty"`
	Documents          []QualificationDocument `json:"documents"`
	Version            string                  `json:"-"`
	CompatibleVersions []string                `json:"-"`
	PipelineVersion    string                  `json:"pipelineVersion"`
	LeaseToken         string                  `json:"-"`
	LeaseUntil         time.Time               `json:"-"`
	Attempts           int                     `json:"-"`
}

func (i QualificationInput) WaitingForImport() bool {
	if i.Card.Status == ProcurementStatusAwaitingOpen {
		return true
	}
	if i.Card.Status == ProcurementStatusClosed || i.CardUnavailable {
		return false
	}
	if i.CardChanged {
		return true
	}
	if i.Card.SubmissionClosed(time.Now()) {
		return false
	}
	if i.CardVersion == "" {
		return true
	}
	return slices.ContainsFunc(i.Documents, func(doc QualificationDocument) bool {
		return doc.State == "pending" || doc.State == "missing"
	})
}
