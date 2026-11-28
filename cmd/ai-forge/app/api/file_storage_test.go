package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	reader, _, err := tenderFileStorage(config)
	require.ErrorContains(t, err, "credential files")
	require.Nil(t, reader)

	dir := t.TempDir()
	config.ReadinessProbeKey = "sha256/" + strings.Repeat("a", 64)
	config.AccessKeyIDFile = filepath.Join(dir, "accessKeyId")
	config.SecretAccessKeyFile = filepath.Join(dir, "secretAccessKey")
	reader, _, err = tenderFileStorage(config)
	require.ErrorContains(t, err, "reading S3 access key ID")
	require.Nil(t, reader)

	require.NoError(t, os.WriteFile(config.AccessKeyIDFile, []byte("fixture-access"), 0o600))
	require.NoError(t, os.WriteFile(config.SecretAccessKeyFile, []byte("fixture-secret"), 0o600))
	reader, _, err = tenderFileStorage(config)
	require.NoError(t, err)
	require.NotNil(t, reader)
}

func TestTenderFileStorageReadiness(t *testing.T) {
	key := "sha256/" + strings.Repeat("a", 64)
	dir := t.TempDir()
	config := &s3.Config{
		Bucket: "private-documents", ReadinessProbeKey: key,
		AccessKeyIDFile: filepath.Join(dir, "accessKeyId"), SecretAccessKeyFile: filepath.Join(dir, "secretAccessKey"),
	}
	require.NoError(t, os.WriteFile(config.AccessKeyIDFile, []byte("fixture-access"), 0o600))
	require.NoError(t, os.WriteFile(config.SecretAccessKeyFile, []byte("fixture-secret"), 0o600))

	for _, test := range []struct {
		name   string
		status int
	}{
		{name: "readable", status: http.StatusPartialContent},
		{name: "denied", status: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Has("location") {
					_, _ = io.WriteString(w, "<LocationConstraint>us-east-1</LocationConstraint>")
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/private-documents/"+key ||
					r.Header.Get("Range") != "bytes=0-0" ||
					!strings.Contains(r.Header.Get("Authorization"), "Credential=fixture-access/") {

					t.Errorf("unexpected probe request %s %s range=%q", r.Method, r.URL.Path, r.Header.Get("Range"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if test.status == http.StatusForbidden {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
					return
				}
				w.Header().Set("Content-Range", "bytes 0-0/4")
				w.Header().Set("Last-Modified", "Thu, 26 Nov 2026 12:00:00 GMT")
				w.Header().Set("ETag", "\"probe\"")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, "p")
			}))
			defer s3Server.Close()
			config.Endpoint = s3Server.URL
			reader, probes, err := tenderFileStorage(config)
			require.NoError(t, err)
			require.NotNil(t, reader)
			require.Len(t, probes, 1)
			err = probes[0](t.Context())
			if test.status == http.StatusForbidden {
				require.ErrorContains(t, err, "reading tender file storage probe")
				return
			}
			require.NoError(t, err)
		})
	}
}
