package worker

import (
	"context"
	"log/slog"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type WorkManager interface {
	ProcessNext(context.Context, entities.ProcurementStage) (bool, error)
}

type Worker struct {
	manager WorkManager
	log     *slog.Logger
	stage   entities.ProcurementStage
}

func New(manager WorkManager, log *slog.Logger, stage entities.ProcurementStage) *Worker {
	return &Worker{manager: manager, log: log, stage: stage}
}

func (w *Worker) Run(ctx context.Context) error {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			done, err := w.manager.ProcessNext(ctx, w.stage)
			if err != nil && ctx.Err() == nil {
				w.log.WarnContext(ctx, "procurement work failed",
					slog.String("stage", string(w.stage)), slog.Any("error", err))
			}
			if done && err == nil {
				timer.Reset(0)
			} else {
				timer.Reset(time.Second)
			}
		}
	}
}
