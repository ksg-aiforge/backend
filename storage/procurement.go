package storage

import (
	"context"
	"errors"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

var (
	ErrPollActive                          = errors.New("procurement source already has an active poll")
	ErrStaleLease                          = errors.New("procurement lease expired or changed owner")
	ErrProcurementObjectNotFound           = errors.New("procurement object not found")
	ErrAttachmentNotModifiedWithoutVersion = errors.New("attachment returned 304 without a current version")
	ErrInvalidPageToken                    = errors.New("invalid page token")
	ErrTenderListNotPrepared               = errors.New("tender list projection is not prepared")
)

type Procurement interface {
	Transactional
	ProcurementReconciliationDue(context.Context, string, time.Time) (bool, error)
	ProcurementBacklog(context.Context) ([]entities.ProcurementBacklog, error)
	BeginProcurementPoll(context.Context, string, entities.ProcurementPollMode) (entities.ProcurementPoll, error)
	RenewProcurementPoll(context.Context, entities.ProcurementPoll) error
	SaveProcurementListPage(context.Context, entities.ProcurementPoll, entities.ProcurementListObservation) error
	FinishProcurementPoll(context.Context, entities.ProcurementPoll, entities.ProcurementPollResult) error
	EnqueueDueProcurementCards(context.Context, string, time.Time) error
	ClaimProcurementWork(
		ctx context.Context,
		stage entities.ProcurementStage,
		limit int,
		sources []string,
		preferred string,
	) ([]entities.ProcurementClaim, error)
	SaveProcurementCard(context.Context, entities.ProcurementClaim, entities.ProcurementCard) error
	SaveProcurementAttachment(context.Context, entities.ProcurementClaim, entities.ProcurementAttachment) error
	SaveProcurementAttachmentPDF(context.Context, entities.ProcurementClaim, entities.ProcurementObject) error
	EnqueueMissingProcurementAttachmentPDFs(context.Context, int) (int, error)
	FailProcurementWork(context.Context, entities.ProcurementClaim, entities.ProcurementWorkFailure) error
}
