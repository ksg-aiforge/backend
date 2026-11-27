package source

import (
	"context"
	"io"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type Connector interface {
	List(context.Context, ListQuery) (ListPage, error)
	Card(context.Context, CardQuery) (Card, error)
	Attachment(context.Context, AttachmentRequest) (AttachmentResult, error)
	Capabilities() Capabilities
}

type Capabilities struct {
	UpdatesKnownRecords  bool
	StableCursor         bool
	UnorderedPublication bool
	PublishedNewestFirst bool
}

type ListQuery struct {
	Mode           entities.ProcurementPollMode
	From           time.Time
	To             time.Time
	PublishedSince time.Time
	Cursor         string
}

type ListPage struct {
	Observations []entities.ProcurementSummary
	Raw          []byte
	MediaType    string
	NextCursor   string
	End          bool
}

type CardQuery struct {
	Key     entities.ProcurementKey
	URL     string
	CardURL string
	Summary entities.ProcurementSummary
}

type RawResponse struct {
	Data      []byte
	MediaType string
}

type Card struct {
	Record  entities.ProcurementCard
	Raw     []RawResponse
	Partial bool
}

type AttachmentRequest struct {
	File         entities.ProcurementFile
	ETag         string
	LastModified string
}

type AttachmentResult struct {
	Body               io.ReadCloser
	NotModified        bool
	MediaType          string
	ContentDisposition string
	ETag               string
	LastModified       string
}
