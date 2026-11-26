package qualification

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type Converter struct {
	client   *http.Client
	endpoint *url.URL
	origin   *url.URL
}

func NewConverter(client *http.Client, endpoint, documentOrigin *url.URL) *Converter {
	return &Converter{client: client, endpoint: endpoint.JoinPath("api/v1/convert"), origin: documentOrigin}
}

func (c *Converter) Extract(ctx context.Context, file entities.QualificationDocument) (DocumentText, error) {
	result := DocumentText{File: file, Limited: true}
	source, err := c.documentURL(file)
	if err != nil {
		return result, err
	}
	payload, err := json.Marshal(struct {
		FileURL      string `json:"file_url"`
		OutputFormat string `json:"output_format"`
		Compact      bool   `json:"compact"`
	}{FileURL: source.String(), OutputFormat: "markdown", Compact: true})
	if err != nil {
		return result, fmt.Errorf("encoding conversion request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return result, errors.New("creating conversion request")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		return result, errors.New("sending conversion request")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result, fmt.Errorf("converter returned HTTP %d", response.StatusCode)
	}

	var decoded struct {
		Content  string     `json:"content"`
		Method   string     `json:"method"`
		Usage    ModelUsage `json:"usage"`
		Warnings []string   `json:"warnings"`
	}
	raw, err := readResponse(response.Body, 1<<20)
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(raw, &decoded); err != nil {
		return result, errors.New("decoding conversion response")
	}
	result.Text, result.Method, result.Usage = decoded.Content, decoded.Method, decoded.Usage
	result.Limited = len(decoded.Warnings) > 0 || strings.TrimSpace(decoded.Content) == ""
	return result, nil
}

func (c *Converter) documentURL(file entities.QualificationDocument) (*url.URL, error) {
	if file.State != "ready" || file.Object == nil {
		return nil, errors.New("current attachment is unavailable")
	}
	key := file.Object.SHA256
	digest, err := hex.DecodeString(key)
	if err != nil || len(digest) != 32 || file.Object.Key != "sha256/"+key {
		return nil, errors.New("invalid attachment version")
	}
	extension := strings.ToLower(path.Ext(path.Base(strings.ReplaceAll(file.File.Name, "\\", "/"))))
	switch extension {
	case ".doc", ".docx", ".pdf", ".xls", ".xlsx", ".txt", ".rtf", ".odt", ".csv", ".html", ".htm",
		".xml", ".png", ".jpg", ".jpeg", ".tiff":
		return c.origin.JoinPath("sha256", key+extension), nil
	default:
		return nil, errors.New("unsupported attachment format")
	}
}
