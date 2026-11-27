package fabrikant

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

func TestEISAttachmentRequiresHTTPS(t *testing.T) {
	original := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("regular attachment"))
	}))
	t.Cleanup(original.Close)
	endpoint, err := url.Parse(original.URL)
	require.NoError(t, err)

	client := original.Client()
	client.Transport = requestRewriter{client.Transport, endpoint}
	connector := New(client, endpoint)
	result, err := connector.Attachment(t.Context(), source.AttachmentRequest{
		File: entities.ProcurementFile{URL: "http://zakupki.gov.ru/file"},
	})
	if result.Body != nil {
		_ = result.Body.Close()
	}
	require.ErrorContains(t, err, "requires HTTPS on zakupki.gov.ru")
}

type requestRewriter struct {
	transport http.RoundTripper
	endpoint  *url.URL
}

func (r requestRewriter) RoundTrip(req *http.Request) (*http.Response, error) {
	local := req.Clone(req.Context())
	local.URL.Scheme, local.URL.Host = r.endpoint.Scheme, r.endpoint.Host
	return r.transport.RoundTrip(local)
}
