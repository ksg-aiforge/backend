package server

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
)

func TestTenderFilesWithoutObjectReader(t *testing.T) {
	reader := &tenderReader{
		found: true,
		detail: manager.TenderDetail{Files: []manager.TenderFile{{
			ID: "file", Name: "document.docx", URL: "https://market.test/document.docx",
			HasOriginal: true, OriginalHash: "old", PreviewState: "ready",
		}}},
	}
	_, handler := testTenderHandler(t, reader, time.Now())
	for _, suffix := range []string{"original", "preview.pdf?v=old"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tenders/request/files/file/"+suffix, nil))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tenders/request", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "https://market.test/document.docx")
	require.NotContains(t, rec.Body.String(), "previewUrl")
	require.NotContains(t, rec.Body.String(), "originalUrl")
}

func TestTenderFilePreviewRangeAndScope(t *testing.T) {
	const pdf = "%PDF-1.4\npreview\n%%EOF"
	const original = "original office contents"
	reader := &tenderReader{
		found: true,
		detail: manager.TenderDetail{TenderSummary: manager.TenderSummary{ID: "request"}, Files: []manager.TenderFile{
			{ID: "file", Name: "Terms.docx", HasOriginal: true, OriginalHash: "current", PreviewState: "ready"},
			{ID: "pending", Name: "Pending.docx", HasOriginal: true, PreviewState: "pending"},
			{ID: "blocked", Name: "Blocked.docx", PreviewState: "unavailable"},
		}},
		files: map[string]entities.TenderReadFile{
			"request/file": {
				File: entities.ProcurementFile{Name: "Условия.docx"}, OriginalHash: "current",
				Original: &entities.ProcurementObject{Key: "source", DownloadName: "Условия.docx"},
				Preview:  &entities.ProcurementObject{Key: "pdf"},
			},
		},
	}
	objects := &memoryTenderObjects{content: map[string]string{"source": original, "pdf": pdf}}
	service := NewTenderServer(reader, objects, nil)
	handler, err := NewHandler(t.Context(), service, nil, nil, "")
	require.NoError(t, err)
	base := "/api/v1/tenders/request/files/file/"
	for _, tc := range []struct {
		path, rangeHeader string
		status            int
	}{
		{base + "preview.pdf?v=current", "bytes=0-4", http.StatusPartialContent},
		{base + "preview.pdf?v=current", "", http.StatusOK},
		{base + "preview.pdf?v=current", "bytes=100-110", http.StatusRequestedRangeNotSatisfiable},
		{base + "preview.pdf?v=old", "bytes=0-4", http.StatusNotFound},
		{"/api/v1/tenders/other-lot/files/file/preview.pdf?v=current", "bytes=0-4", http.StatusNotFound},
		{base + "original", "", http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Range", tc.rangeHeader)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, tc.status, rec.Code, "%s", tc.path)
		if tc.status == http.StatusPartialContent {
			require.Equal(t, "%PDF-", rec.Body.String())
			require.Equal(t, "application/pdf", rec.Header().Get("Content-Type"))
			require.Equal(t, fmt.Sprintf("bytes 0-4/%d", len(pdf)), rec.Header().Get("Content-Range"))
		}
		if strings.HasSuffix(tc.path, "/original") {
			require.Equal(t, original, rec.Body.String())
			disposition, params, parseErr := mime.ParseMediaType(rec.Header().Get("Content-Disposition"))
			require.NoError(t, parseErr)
			require.Equal(t, "attachment", disposition)
			require.Equal(t, "Условия.docx", params["filename"])
		}
	}
	require.Equal(t, []string{"pdf", "pdf", "pdf", "source"}, objects.opened)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tenders/request", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), base+"preview.pdf?v=current")
	require.Contains(t, rec.Body.String(), base+"original")
	require.Contains(t, rec.Body.String(), `"previewState":"pending"`)
	require.Contains(t, rec.Body.String(), `"previewState":"unavailable"`)
}

type memoryTenderObjects struct {
	content map[string]string
	opened  []string
}

func (s *memoryTenderObjects) OpenProcurementObject(_ context.Context, key string) (io.ReadSeekCloser, error) {
	s.opened = append(s.opened, key)
	return memoryTenderObject{strings.NewReader(s.content[key])}, nil
}

type memoryTenderObject struct{ *strings.Reader }

func (memoryTenderObject) Close() error { return nil }
