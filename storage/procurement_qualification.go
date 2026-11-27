package storage

import (
	"context"
	"errors"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

var ErrStaleQualification = errors.New("procurement qualification input or lease is stale")

type ProcurementQualification interface {
	ScheduleQualification(context.Context, string, int) error
	ClaimQualification(context.Context, string) (*entities.QualificationInput, error)
	SaveQualification(context.Context, entities.QualificationInput, []entities.QualificationAdmission, *time.Time) error
	ReadQualification(context.Context, entities.ProcurementKey, string) (
		entities.QualificationInput, []entities.QualificationAdmission, error,
	)
}

var ErrMatchingCallExhausted = errors.New("matching model call budget exhausted")
