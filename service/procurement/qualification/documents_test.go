package qualification

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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
	origin := &url.URL{Scheme: "https", Host: "docs.example.invalid", Path: "/procurement"}
	digest := strings.Repeat("a", 64)
	doc := entities.QualificationDocument{
		File: entities.ProcurementFile{
			Name: "Проект контракта.docx",
			URL:  "https://source.example.invalid/different",
		},
		Object: &entities.ProcurementObject{SHA256: digest, Key: "sha256/" + digest},
		State:  "ready",
	}
	result, err := NewConverter(srv.Client(), endpoint, origin).Extract(t.Context(), doc)
	require.NoError(t, err)
	require.Equal(t, "Лицензия Альт Образование 11", result.Text)
	require.False(t, result.Limited)
	request := <-inputs
	require.Equal(t, "https://docs.example.invalid/procurement/sha256/"+digest+".docx", request["file_url"])
	require.Equal(t, "markdown", request["output_format"])
	require.Equal(t, true, request["compact"])
}
