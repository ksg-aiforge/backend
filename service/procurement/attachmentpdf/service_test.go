package attachmentpdf

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestAttachmentPDFUsesExactSignedOriginal(t *testing.T) {
	const pdf = "%PDF-1.4\n%%EOF"
	original := entities.ProcurementObject{
		Key: "sha256/" + strings.Repeat("b", 64), SHA256: strings.Repeat("b", 64),
		DownloadName: "Условия.pptx", MediaType: "application/octet-stream",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/convert-to-pdf" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["file_name"] != "Условия.pptx" || body["file_url"] != "https://store.example/object?signature=test" {
			t.Errorf("unexpected conversion request")
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte(pdf))
	}))
	defer srv.Close()
	endpoint, err := url.Parse(srv.URL)
	require.NoError(t, err)
	objects := testObjects{prefix: []byte("PK001")}
	service := New(srv.Client(), endpoint, &objects, &objects)
	result, err := service.Render(t.Context(), entities.ProcurementFile{}, original)
	require.NoError(t, err)
	require.Equal(t, original.Key, objects.signedKey)
	require.Equal(t, 5*time.Minute, objects.ttl)
	require.Equal(t, "application/pdf", result.MediaType)
	require.Equal(t, pdf, string(objects.stored))
}

func TestAttachmentPDFReusesPDFObject(t *testing.T) {
	hash := strings.Repeat("a", 64)
	objects := testObjects{prefix: []byte("%PDF-")}
	s := New(nil, &url.URL{}, &objects, &objects)
	original := entities.ProcurementObject{Key: "sha256/" + hash, SHA256: hash}
	result, err := s.Render(t.Context(), entities.ProcurementFile{}, original)
	require.NoError(t, err)
	require.Equal(t, original, result)
	require.Empty(t, objects.signedKey)
	require.Empty(t, objects.stored)
}

func TestAttachmentPDFRecoversExtensionFromMediaType(t *testing.T) {
	for _, tc := range []struct {
		name  string
		media string
	}{
		{"Document.pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
		{"Document.ods", "application/vnd.oasis.opendocument.spreadsheet"},
		{"Document.eml", "message/rfc822"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body["file_name"] != tc.name {
					t.Errorf("file_name=%q, want %q", body["file_name"], tc.name)
				}
				w.Header().Set("Content-Type", "application/pdf")
				_, _ = w.Write([]byte("%PDF-1.4\n%%EOF"))
			}))
			defer srv.Close()
			endpoint, err := url.Parse(srv.URL)
			require.NoError(t, err)
			objects := &testObjects{prefix: []byte("file-")}
			service := New(srv.Client(), endpoint, objects, objects)
			hash := strings.Repeat("b", 64)
			_, err = service.Render(t.Context(), entities.ProcurementFile{Name: "Document"}, entities.ProcurementObject{
				Key: "sha256/" + hash, SHA256: hash, MediaType: tc.media,
			})
			require.NoError(t, err)
		})
	}
}

func TestAttachmentPDFClassifiesResponse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		terminal bool
	}{
		{"unprocessable", http.StatusUnprocessableEntity, `{"error":"unsupported_request"}`, true},
		{"too large", http.StatusRequestEntityTooLarge, "", true},
		{"unavailable", http.StatusServiceUnavailable, `{"error":"overloaded"}`, false},
		{"untrusted message", http.StatusUnprocessableEntity, `{"message":"signature=test"}`, false},
		{"unexpected content", http.StatusOK, "<html>signature=test</html>", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			endpoint, err := url.Parse(srv.URL)
			require.NoError(t, err)
			objects := testObjects{prefix: []byte("DOCX-")}
			hash := strings.Repeat("b", 64)
			original := entities.ProcurementObject{Key: "sha256/" + hash, SHA256: hash, DownloadName: "file.docx"}
			service := New(srv.Client(), endpoint, &objects, &objects)
			_, err = service.Render(t.Context(), entities.ProcurementFile{}, original)
			var failure *RenderError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, tc.terminal, failure.Terminal)
			if tc.status == http.StatusServiceUnavailable {
				require.Equal(t, 30*time.Second, failure.RetryAfter)
			}
			require.NotContains(t, err.Error(), "signature")
			require.Empty(t, objects.stored)
		})
	}
}

type testObjects struct {
	prefix    []byte
	signedKey string
	ttl       time.Duration
	stored    []byte
}

func (s *testObjects) PresignGet(_ context.Context, key string, ttl time.Duration) (*url.URL, error) {
	s.signedKey, s.ttl = key, ttl
	return url.Parse("https://store.example/object?signature=test")
}

func (s *testObjects) ReadPrefix(context.Context, string, int64) ([]byte, error) {
	return s.prefix, nil
}

func (s *testObjects) Store(_ context.Context, body []byte, mediaType string) (entities.ProcurementObject, error) {
	s.stored = body
	return entities.ProcurementObject{MediaType: mediaType}, nil
}
