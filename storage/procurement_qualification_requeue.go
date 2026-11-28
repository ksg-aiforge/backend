package storage

import "git.limits.run/ksg/ai_forge/backend/entities"

// SubjectFirstRequeueEntry identifies the saved result seen in the operator's preview.
type SubjectFirstRequeueEntry struct {
	Key                  entities.ProcurementKey           `json:"key"`
	InputVersion         string                            `json:"inputVersion"`
	PipelineVersion      string                            `json:"pipelineVersion"`
	SubjectPath          entities.QualificationSubjectPath `json:"subjectPath"`
	SubjectVersion       string                            `json:"subjectVersion"`
	AdmissionFingerprint string                            `json:"admissionFingerprint"`
}

type SubjectFirstRequeueStatus string

const (
	SubjectFirstRequeueReady    SubjectFirstRequeueStatus = "ready"
	SubjectFirstRequeueApplied  SubjectFirstRequeueStatus = "requeued"
	SubjectFirstRequeueUnmarked SubjectFirstRequeueStatus = "no_matching_subject_result"
	SubjectFirstRequeueLeased   SubjectFirstRequeueStatus = "active_lease"
	SubjectFirstRequeueStale    SubjectFirstRequeueStatus = "stale_result"
	SubjectFirstRequeueClosed   SubjectFirstRequeueStatus = "closed"
	SubjectFirstRequeueWaiting  SubjectFirstRequeueStatus = "waiting_for_import"
)
