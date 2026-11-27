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
	"time"
	"unicode"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/roseltorg"
)

const (
	jpegExtension         = ".jpg"
	htmlExtension         = ".html"
	secureScheme          = "https"
	documentURLLifetime   = 2 * time.Minute
	documentSourceVersion = "signed-s3-get-v1"
	readyDocument         = "ready"
)

type AttachmentURLSigner interface {
	PresignGet(ctx context.Context, key string, validFor time.Duration) (*url.URL, error)
}

type Converter struct {
	client   *http.Client
	endpoint *url.URL
	signer   AttachmentURLSigner
}

func NewConverter(client *http.Client, endpoint *url.URL, signer AttachmentURLSigner) *Converter {
	return &Converter{client: client, endpoint: endpoint.JoinPath("api/v1/convert"), signer: signer}
}

func (c *Converter) Extract(ctx context.Context, file entities.QualificationDocument) (DocumentText, error) {
	result := DocumentText{File: file, Limited: true}
	fileName, err := conversionFileName(file)
	if err != nil {
		return result, err
	}
	source, err := c.signer.PresignGet(ctx, file.Object.Key, documentURLLifetime)
	if err != nil {
		return result, errors.New("signing the saved attachment for conversion")
	}
	if source == nil || source.Scheme != secureScheme || source.Hostname() == "" ||
		source.User != nil || source.RawQuery == "" {

		return result, errors.New("attachment requires a signed HTTPS download URL")
	}

	payload, err := json.Marshal(struct {
		FileName     string `json:"file_name"`
		FileURL      string `json:"file_url"`
		OutputFormat string `json:"output_format"`
		Compact      bool   `json:"compact"`
	}{
		FileName:     fileName,
		FileURL:      source.String(),
		OutputFormat: "markdown",
		Compact:      true,
	})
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

func conversionFileName(file entities.QualificationDocument) (string, error) {
	if file.State != readyDocument || file.Object == nil {
		return "", errors.New("current attachment is unavailable")
	}
	key := file.Object.SHA256
	digest, err := hex.DecodeString(key)
	if err != nil || len(digest) != 32 || file.Object.Key != "sha256/"+key {
		return "", errors.New("invalid attachment version")
	}
	label := file.File.Name
	if name := file.Object.DownloadName; supportedDocumentExtension(strings.ToLower(path.Ext(name))) {
		label = name
	}
	if strings.ContainsFunc(label, unicode.IsControl) {
		return "", errors.New("invalid attachment name")
	}
	name := strings.TrimSpace(path.Base(strings.ReplaceAll(label, "\\", "/")))
	if name == "" || name == "." || name == "/" || name == ".." {
		name = "attachment"
	}

	extension := strings.ToLower(path.Ext(name))
	mediaExtension := entities.ProcurementMediaExtension(file.Object.MediaType)
	if supportedDocumentExtension(extension) && len(extension) != len(name) {
		if mediaExtension == htmlExtension && normalizedExtension(extension) != htmlExtension {
			return "", errors.New("HTML response is not the named document")
		}
		return name, nil
	}
	if mediaExtension == htmlExtension {
		return "", errors.New("HTML attachment requires an explicit file name")
	}
	if originalExtension := roseltorgDownloadExtension(file.File.URL); originalExtension != "" {
		mediaExtension = originalExtension
	}
	if mediaExtension == "" {
		return "", errors.New("unsupported attachment format")
	}
	if len(extension) == len(name) {
		name = "attachment"
	}
	return name + mediaExtension, nil
}

func normalizedExtension(extension string) string {
	switch extension {
	case ".jpeg":
		return jpegExtension
	case ".htm":
		return htmlExtension
	default:
		return extension
	}
}

func supportedDocumentExtension(extension string) bool {
	switch normalizedExtension(extension) {
	case ".doc", ".docx", ".pdf", ".xls", ".xlsx", ".txt", ".rtf", ".odt", ".csv", htmlExtension,
		".xml", ".png", jpegExtension, ".tiff":
		return true
	default:
		return false
	}
}

func roseltorgDownloadExtension(rawURL string) string {
	// The object was already saved. Use only the original name in the public download path as a type hint.
	extension := normalizedExtension(strings.ToLower(path.Ext(roseltorg.DownloadName(rawURL))))
	if extension != htmlExtension && supportedDocumentExtension(extension) {
		return extension
	}
	return ""
}
