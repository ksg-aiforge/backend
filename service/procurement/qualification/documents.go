package qualification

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
	"path"
	"strings"
	"time"
	"unicode"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	pdfMediaType          = "application/pdf"
	binaryMediaType       = "application/octet-stream"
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
	if strings.ContainsFunc(file.File.Name, unicode.IsControl) {
		return "", errors.New("invalid attachment name")
	}
	name := strings.TrimSpace(path.Base(strings.ReplaceAll(file.File.Name, "\\", "/")))
	if name == "" || name == "." || name == "/" || name == ".." {
		name = "attachment"
	}

	extension := strings.ToLower(path.Ext(name))
	mediaType, _, _ := mime.ParseMediaType(file.Object.MediaType)
	mediaExtension := extensionForMediaType(mediaType)
	if supportedDocumentExtension(extension) && len(extension) != len(name) {
		if mediaExtension != "" && normalizedExtension(extension) != mediaExtension {
			return "", errors.New("attachment name conflicts with saved media type")
		}
		return name, nil
	}
	if mediaExtension == htmlExtension {
		return "", errors.New("HTML attachment requires an explicit file name")
	}
	if mediaExtension == "" && (file.Object.MediaType == "" || mediaType == binaryMediaType) {
		mediaExtension = roseltorgDownloadExtension(file.File.URL)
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

func extensionForMediaType(mediaType string) string {
	switch mediaType {
	case pdfMediaType:
		return ".pdf"
	case "application/msword":
		return ".doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return ".docx"
	case "application/vnd.ms-excel":
		return ".xls"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return ".xlsx"
	case "application/vnd.oasis.opendocument.text":
		return ".odt"
	case "application/rtf", "text/rtf":
		return ".rtf"
	case "text/csv":
		return ".csv"
	case "text/plain":
		return ".txt"
	case "text/xml", "application/xml":
		return ".xml"
	case "text/html", "application/xhtml+xml":
		return htmlExtension
	case "image/png":
		return ".png"
	case "image/jpeg":
		return jpegExtension
	case "image/tiff":
		return ".tiff"
	default:
		return ""
	}
}

func roseltorgDownloadExtension(rawURL string) string {
	// The object was already saved. Use only the original name in the public download path as a type hint.
	address, err := url.Parse(rawURL)
	if err != nil || address.Scheme != secureScheme || address.Host != "com.roseltorg.ru" || address.User != nil {
		return ""
	}
	if !strings.HasPrefix(address.Path, "/file/get/t/") || path.Base(path.Dir(address.Path)) != "name" {
		return ""
	}
	extension := normalizedExtension(strings.ToLower(path.Ext(address.Path)))
	if extension != htmlExtension && supportedDocumentExtension(extension) {
		return extension
	}
	return ""
}
