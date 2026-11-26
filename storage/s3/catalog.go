package s3

import (
	"context"
	"fmt"
	"io"

	minio "github.com/minio/minio-go/v7"
)

// singlePutLimit is the largest object uploaded with one request; bigger bodies use the multipart upload.
const singlePutLimit = 64 << 20

// Put writes the body under a fixed key and replaces an existing object.
func (s *Storage) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	options := minio.PutObjectOptions{ContentType: contentType, DisableMultipart: size >= 0 && size <= singlePutLimit}
	if _, err := s.client.PutObject(ctx, key, body, size, options); err != nil {
		return fmt.Errorf("putting object %s: %w", key, err)
	}

	return nil
}
