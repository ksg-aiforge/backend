package entities

import "time"

type ProcurementStage string

const (
	ProcurementStageCard          ProcurementStage = "card"
	ProcurementStageAttachment    ProcurementStage = "attachment"
	ProcurementStageAttachmentPDF ProcurementStage = "attachment_pdf"
	ProcurementStageQualification ProcurementStage = "qualification"
)

type ProcurementPoll struct {
	Source           string
	Token            string
	Mode             ProcurementPollMode
	StartedAt        time.Time
	CompletedThrough *time.Time
	Cursor           string
}

type ProcurementPollResult struct {
	Complete    bool // The requested range was exhausted. A bounded poll can succeed without this.
	ErrorCode   string
	Interrupted bool // Preserve the previous result after a shutdown cancellation.
}

type ProcurementObject struct {
	DownloadName string `json:"downloadName,omitempty"`
	Key          string `json:"key"`
	SHA256       string `json:"sha256"`
	MediaType    string `json:"mediaType"`
	Size         int64  `json:"size"`
}

type ProcurementListObservation struct {
	PublishedSince time.Time
	Records        []ProcurementSummary
	Raw            *ProcurementObject
	NextCursor     string
}

type ProcurementClaim struct {
	Key           ProcurementKey
	Stage         ProcurementStage
	Token         string
	Attempt       int
	FileKey       string
	URL           string
	CardURL       string
	Summary       ProcurementSummary
	CurrentStatus ProcurementStatus
	File          ProcurementFile
	ETag          string
	LastModified  string
	AttachmentPDF *ProcurementAttachmentPDFInput
}

type ProcurementAttachmentPDFInput struct {
	Original ProcurementObject
}

type ProcurementAttachment struct {
	Object       *ProcurementObject
	ETag         string
	LastModified string
}

type ProcurementWorkFailure struct {
	Reason      string
	RetryAt     *time.Time
	RefreshCard bool
	Raw         []ProcurementObject
}

type ProcurementBacklog struct {
	Source  string           `db:"source"`
	Stage   ProcurementStage `db:"stage"`
	Pending int64            `db:"pending"`
}
