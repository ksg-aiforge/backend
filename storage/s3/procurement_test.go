package s3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/require"
)

type memoryBucket struct {
	put  map[string][]byte
	seen string
}

func (bucket *memoryBucket) PutObject(
	_ context.Context, key string, body io.Reader, _ int64, options minio.PutObjectOptions,
) (minio.UploadInfo, error) {

	bucket.seen = options.Header().Get("If-None-Match")
	if _, exists := bucket.put[key]; exists {
		response := minio.ErrorResponse{Code: "PreconditionFailed", StatusCode: http.StatusPreconditionFailed}
		return minio.UploadInfo{}, fmt.Errorf("putting object: %w", response)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return minio.UploadInfo{}, fmt.Errorf("reading test object: %w", err)
	}
	bucket.put[key] = data

	return minio.UploadInfo{Key: key}, nil
}

func TestAttachmentVersionUsesContentHash(t *testing.T) {
	bucket := &memoryBucket{put: make(map[string][]byte)}
	archive := New(bucket)

	first, err := archive.Store(t.Context(), []byte("first version"), "text/plain")
	require.NoError(t, err)

	same, err := archive.Store(t.Context(), []byte("first version"), "text/plain")
	require.NoError(t, err)
	require.Equal(t, first.Key, same.Key)
	require.Equal(t, "*", bucket.seen)
	require.Len(t, bucket.put, 1)

	second, err := archive.Store(t.Context(), []byte("new bytes"), "text/plain")
	require.NoError(t, err)
	require.NotEqual(t, first.Key, second.Key)
	require.Len(t, bucket.put, 2)
}
