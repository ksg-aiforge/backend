package s3

import (
	"context"
	"errors"
	"io"

	"github.com/minio/minio-go/v7"

	"git.limits.run/ksg/ai_forge/backend/storage"
)

type objectReader interface {
	Open(context.Context, string) (io.ReadSeekCloser, error)
}

type ProcurementReader struct {
	client objectReader
}

func NewProcurementReader(client objectReader) *ProcurementReader {
	return &ProcurementReader{client: client}
}

func (s *ProcurementReader) OpenProcurementObject(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	object, err := s.client.Open(ctx, key)
	var response minio.ErrorResponse
	if errors.As(err, &response) && response.Code == "NoSuchKey" {
		return nil, storage.ErrProcurementObjectNotFound
	}
	return object, err
}
