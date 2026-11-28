package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
)

func TestTenderObjectReaderRequiresCredentialFiles(t *testing.T) {
	config := &s3.Config{
		Endpoint: "s3.example.invalid",
		Bucket:   "ai-forge",
		UseSSL:   true,
	}
	reader, err := tenderObjectReader(config)
	require.ErrorContains(t, err, "credential files")
	require.Nil(t, reader)

	dir := t.TempDir()
	config.AccessKeyIDFile = filepath.Join(dir, "accessKeyId")
	config.SecretAccessKeyFile = filepath.Join(dir, "secretAccessKey")
	reader, err = tenderObjectReader(config)
	require.ErrorContains(t, err, "reading S3 access key ID")
	require.Nil(t, reader)

	require.NoError(t, os.WriteFile(config.AccessKeyIDFile, []byte("fixture-access"), 0o600))
	require.NoError(t, os.WriteFile(config.SecretAccessKeyFile, []byte("fixture-secret"), 0o600))
	reader, err = tenderObjectReader(config)
	require.NoError(t, err)
	require.NotNil(t, reader)
}
