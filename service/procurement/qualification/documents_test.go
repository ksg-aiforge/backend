package qualification

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestExtractDocumentUsesSavedVersion(t *testing.T) {
	inputs := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v1/convert" {
			http.NotFound(w, req)
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		inputs <- payload
		_, _ = io.WriteString(w, "{\"content\":\"Лицензия Альт Образование 11\",\"method\":\"conversion\"}")
	}))
	defer srv.Close()
	endpoint, err := url.Parse(srv.URL)
	require.NoError(t, err)
	signed := &url.URL{
		Scheme:   "https",
		Host:     "s3.example.invalid",
		Path:     "/private/sha256/" + strings.Repeat("a", 64),
		RawQuery: "X-Amz-Signature=test-signature",
	}
	digest := strings.Repeat("a", 64)
	doc := entities.QualificationDocument{
		File: entities.ProcurementFile{
			Name: "Проект контракта",
			URL:  "https://source.example.invalid/different",
		},
		Object: &entities.ProcurementObject{
			SHA256: digest, Key: "sha256/" + digest,
			MediaType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		},
		State: readyDocument,
	}
	var signedKey string
	var validFor time.Duration
	sign := documentSignerFunc(func(_ context.Context, key string, ttl time.Duration) (*url.URL, error) {
		signedKey, validFor = key, ttl
		return signed, nil
	})
	result, err := NewConverter(srv.Client(), endpoint, sign).Extract(t.Context(), doc)
	require.NoError(t, err)
	require.Equal(t, "Лицензия Альт Образование 11", result.Text)
	require.False(t, result.Limited)
	request := <-inputs
	require.Equal(t, doc.Object.Key, signedKey)
	require.Equal(t, 2*time.Minute, validFor)
	require.Equal(t, signed.String(), request["file_url"])
	require.Equal(t, "Проект контракта.docx", request["file_name"])
	require.Equal(t, "markdown", request["output_format"])
	require.Equal(t, true, request["compact"])
}

func TestExtractDocumentDoesNotForwardFailedSigning(t *testing.T) {
	converterURL := &url.URL{Scheme: "http", Host: "converter.example.invalid"}
	digest := strings.Repeat("b", 64)
	document := entities.QualificationDocument{
		State:  readyDocument,
		File:   entities.ProcurementFile{Name: "Извещение.pdf"},
		Object: &entities.ProcurementObject{SHA256: digest, Key: "sha256/" + digest},
	}
	for _, test := range []struct {
		name string
		url  *url.URL
		err  error
	}{
		{name: "failed", err: errors.New("https://s3.example.invalid?X-Amz-Signature=secret")},
		{name: "insecure", url: &url.URL{Scheme: "http", Host: "s3.example.invalid", RawQuery: "X-Amz-Signature=secret"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			sign := documentSignerFunc(func(context.Context, string, time.Duration) (*url.URL, error) {
				return test.url, test.err
			})
			// The converter is never called when signing fails.
			result, err := NewConverter(nil, converterURL, sign).Extract(t.Context(), document)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "X-Amz-Signature")
			require.True(t, result.Limited)
		})
	}
}

type documentSignerFunc func(context.Context, string, time.Duration) (*url.URL, error)

func (f documentSignerFunc) PresignGet(ctx context.Context, key string, ttl time.Duration) (*url.URL, error) {
	return f(ctx, key, ttl)
}

const genericAttachmentType = "application/octet-stream"

func TestConversionFileNameUsesSavedDocumentFormat(t *testing.T) {
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, fileName, media, sourceURL, downloadName, want string
	}{
		{
			name: "confirmed download name", fileName: "Описание",
			downloadName: "Извещение.docx", media: genericAttachmentType, want: "Извещение.docx",
		},
		{name: "PDF label", fileName: "Извещение", media: "application/pdf", want: "Извещение.pdf"},
		{
			name: "DOCX with MIME parameters", fileName: "Документ 27.11.2026",
			media: "application/vnd.openxmlformats-officedocument.wordprocessingml.document; charset=binary",
			want:  "Документ 27.11.2026.docx",
		},
		{name: "DOC label", fileName: "Контракт", media: "application/msword", want: "Контракт.doc"},
		{
			name: "ROS URL with saved generic MIME", fileName: "Контракт", media: genericAttachmentType,
			sourceURL: "https://com.roseltorg.ru/file/get/t/20/id/123/name/original.docx?download=1",
			want:      "Контракт.docx",
		},
		{
			name: "generic type with filename in query", fileName: "Контракт", media: genericAttachmentType,
			sourceURL: "https://example.test/download?name=contract.docx",
		},
		{name: "missing title", media: "application/pdf", want: "attachment.pdf"},
		{name: "reject shell named PDF", fileName: "Contract.pdf", media: "text/html; charset=UTF-8"},
		{
			name: "header cannot override an explicit name", fileName: "Contract.docx", media: "application/pdf",
			want: "Contract.docx",
		},
		{
			name: "original name takes precedence over MIME hint", fileName: "Контракт", media: "application/pdf",
			sourceURL: "https://com.roseltorg.ru/file/get/t/20/id/123/name/original.docx",
			want:      "Контракт.docx",
		},
		{
			name: "unknown ROS URL path", fileName: "Контракт",
			sourceURL: "https://com.roseltorg.ru/file/get/t/20/unrelated/123/name/original.docx",
		},
		{name: "avoid inferring HTML", fileName: "Документы", media: "text/html"},
		{name: "keep existing file name", fileName: "Notice.pdf", media: genericAttachmentType, want: "Notice.pdf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := conversionFileName(entities.QualificationDocument{
				File: entities.ProcurementFile{Name: tc.fileName, URL: tc.sourceURL},
				Object: &entities.ProcurementObject{
					Key: "sha256/" + digest, SHA256: digest, MediaType: tc.media, DownloadName: tc.downloadName,
				},
				State: readyDocument,
			})
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
