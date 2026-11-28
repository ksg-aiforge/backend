package attachmentpdf

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/attachmentname"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	pdfMediaType    = "application/pdf"
	pdfMagic        = "%PDF-"
	invalidFileName = "invalid_file_name"
	maxPDFBytes     = 64 << 20
	presignLifetime = 5 * time.Minute
	AttemptTimeout  = 4 * time.Minute
)

type Source interface {
	PresignGet(context.Context, string, time.Duration) (*url.URL, error)
	ReadPrefix(context.Context, string, int64) ([]byte, error)
}

type ObjectStore interface {
	Store(context.Context, []byte, string) (entities.ProcurementObject, error)
}

type Service struct {
	client   *http.Client
	endpoint *url.URL
	source   Source
	objects  ObjectStore
}

type RenderError struct {
	Reason     string
	Status     int
	RetryAfter time.Duration
	Terminal   bool
}

func (f *RenderError) Error() string {
	if f.Status != 0 {
		return fmt.Sprintf("preparing attachment PDF: %s (HTTP %d)", f.Reason, f.Status)
	}
	return "preparing attachment PDF: " + f.Reason
}

func New(client *http.Client, endpoint *url.URL, source Source, objects ObjectStore) *Service {
	return &Service{
		client:   client,
		endpoint: endpoint.JoinPath("api/v1/convert-to-pdf"),
		source:   source,
		objects:  objects,
	}
}

func (s *Service) Render(
	ctx context.Context, file entities.ProcurementFile, original entities.ProcurementObject,
) (entities.ProcurementObject, error) {

	empty := entities.ProcurementObject{}
	hash, err := hex.DecodeString(original.SHA256)
	if err != nil || len(hash) != 32 || original.Key != "sha256/"+original.SHA256 {
		return empty, &RenderError{Reason: "invalid_original", Terminal: true}
	}
	ctx, cancel := context.WithTimeout(ctx, AttemptTimeout)
	defer cancel()
	prefix, err := s.source.ReadPrefix(ctx, original.Key, int64(len(pdfMagic)))
	if err != nil {
		return empty, &RenderError{Reason: "reading_original"}
	}
	if string(prefix) == pdfMagic {
		return original, nil
	}
	name, err := attachmentname.Resolve(file, original, validExtension)
	if err != nil {
		return empty, &RenderError{Reason: invalidFileName, Terminal: true}
	}
	body, err := s.convert(ctx, original.Key, name)
	if err != nil {
		return empty, err
	}
	object, err := s.objects.Store(ctx, body, pdfMediaType)
	if err != nil {
		return empty, &RenderError{Reason: "storing_pdf"}
	}
	return object, nil
}

func (s *Service) convert(ctx context.Context, key, name string) ([]byte, error) {
	signed, err := s.source.PresignGet(ctx, key, presignLifetime)
	if err != nil || signed == nil || signed.Scheme != "https" || signed.Hostname() == "" ||
		signed.User != nil || signed.RawQuery == "" {

		return nil, &RenderError{Reason: "signing_original"}
	}
	payload, err := json.Marshal(map[string]string{"file_url": signed.String(), "file_name": name})
	if err != nil {
		return nil, &RenderError{Reason: "encoding_request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, &RenderError{Reason: "creating_request"}
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, &RenderError{Reason: "request_failed"}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, classifyFailure(res)
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if media != pdfMediaType {
		return nil, &RenderError{Reason: "invalid_pdf_response"}
	}
	body, err := source.ReadBody(res.Body, maxPDFBytes)
	switch {
	case errors.Is(err, source.ErrBodyTooLarge):
		return nil, &RenderError{Reason: "size_limit", Terminal: true}
	case err != nil:
		return nil, &RenderError{Reason: "reading_pdf"}
	case !bytes.HasPrefix(body, []byte(pdfMagic)):
		return nil, &RenderError{Reason: "invalid_pdf_response"}
	}
	return body, nil
}

func classifyFailure(res *http.Response) *RenderError {
	failure := &RenderError{Reason: "converter_response", Status: res.StatusCode}
	var httpErr *source.HTTPError
	if errors.As(source.ResponseError(res), &httpErr) {
		failure.RetryAfter = httpErr.RetryAfter
	}
	var response struct {
		Code string `json:"error"`
	}
	switch res.StatusCode {
	case http.StatusRequestEntityTooLarge:
		failure.Reason, failure.Terminal = "size_limit", true
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		body, err := source.ReadBody(res.Body, 4<<10)
		if err != nil || json.Unmarshal(body, &response) != nil {
			break
		}
		if res.StatusCode == http.StatusBadRequest && response.Code == invalidFileName {
			failure.Reason, failure.Terminal = invalidFileName, true
		}
		if res.StatusCode == http.StatusUnprocessableEntity {
			switch response.Code {
			case "empty_file", "unsupported_request", "unprocessable_document", "unknown_format":
				failure.Reason, failure.Terminal = response.Code, true
			}
		}
	}
	return failure
}

func validExtension(ext string) bool {
	if len(ext) < 2 || len(ext) > 12 || !strings.HasPrefix(ext, ".") {
		return false
	}
	for _, ch := range ext[1:] {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}
