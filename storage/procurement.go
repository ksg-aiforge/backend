package storage

import (
	"context"
	"errors"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

var (
	ErrPollActive = errors.New("procurement source already has an active poll")
	ErrStaleLease = errors.New("procurement lease expired or changed owner")
)

type Procurement interface {
	Transactional
	ProcurementReconciliationDue(context.Context, string, time.Time) (bool, error)
	ProcurementBacklog(context.Context) ([]entities.ProcurementBacklog, error)
	BeginProcurementPoll(context.Context, string, entities.ProcurementPollMode) (entities.ProcurementPoll, error)
	RenewProcurementPoll(context.Context, entities.ProcurementPoll) error
	SaveProcurementListPage(context.Context, entities.ProcurementPoll, entities.ProcurementListObservation) error
	FinishProcurementPoll(context.Context, entities.ProcurementPoll, bool) error
	EnqueueDueProcurementCards(context.Context, string, time.Time) error
	ClaimProcurementWork(context.Context, entities.ProcurementStage, int) ([]entities.ProcurementClaim, error)
	SaveProcurementCard(context.Context, entities.ProcurementClaim, entities.ProcurementCard) error
	SaveProcurementAttachment(context.Context, entities.ProcurementClaim, entities.ProcurementAttachment) error
	FailProcurementWork(context.Context, entities.ProcurementClaim, entities.ProcurementWorkFailure) error
}
