package s3

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/require"
)

func TestCredentialFileOverridesInlineValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	secret := " value/@+%\n"
	require.NoError(t, os.WriteFile(path, []byte(secret), 0o600))

	resolved, err := keyFromFile("inline", path)
	require.NoError(t, err)
	require.Equal(t, secret, resolved)
	resolved, err = keyFromFile("inline", "")
	require.NoError(t, err)
	require.Equal(t, "inline", resolved)

	_, err = keyFromFile("", path+".missing")
	require.ErrorContains(t, err, "reading credential file")
	require.NotContains(t, err.Error(), secret)
}

func TestPresignGetUsesTheConfiguredBucketAndExactObjectKey(t *testing.T) {
	sdk, err := minio.New("objects.example.invalid", &minio.Options{
		Creds:  credentials.NewStaticV4("test-access", "test-secret", ""),
		Secure: true,
		Region: "us-east-1",
	})
	require.NoError(t, err)
	client := &Client{client: sdk, bucket: "private-documents"}
	key := "sha256/" + strings.Repeat("a", 64)
	signed, err := client.PresignGet(t.Context(), key, 2*time.Minute)
	require.NoError(t, err)
	require.Equal(t, "https", signed.Scheme)
	require.Equal(t, "/private-documents/"+key, signed.Path)
	require.Equal(t, "120", signed.Query().Get("X-Amz-Expires"))
	require.NotEmpty(t, signed.Query().Get("X-Amz-Signature"))
}
