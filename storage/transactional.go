package storage

import "context"

type Transactional interface {
	RunInTx(context.Context, func(context.Context) error) error
	RunInReadTx(context.Context, func(context.Context) error) error
}
