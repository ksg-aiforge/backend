package s3

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/require"
)

type overwritingBucket struct {
	put         map[string][]byte
	conditional string
}

func (bucket *overwritingBucket) PutObject(
	_ context.Context, key string, body io.Reader, _ int64, options minio.PutObjectOptions,
) (minio.UploadInfo, error) {

	bucket.conditional = options.Header().Get("If-None-Match")
	data, err := io.ReadAll(body)
	if err != nil {
		return minio.UploadInfo{}, fmt.Errorf("reading test object: %w", err)
	}
	bucket.put[key] = data

	return minio.UploadInfo{Key: key}, nil
}

func TestPutOverwritesFixedKey(t *testing.T) {
	bucket := &overwritingBucket{put: make(map[string][]byte)}
	archive := New(bucket)

	for _, body := range []string{"first", "second"} {
		reader := strings.NewReader(body)
		require.NoError(t, archive.Put(t.Context(), "catalog/feed/latest.xml", reader, int64(len(body)), "text/xml"))
	}

	require.Equal(t, "second", string(bucket.put["catalog/feed/latest.xml"]))
	require.Empty(t, bucket.conditional, "an overwrite must not send a conditional header")
}
