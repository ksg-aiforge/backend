package bidzaar

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const (
	ID                    = "bidzaar"
	DefaultURL            = "https://bidzaar.com"
	pageSize              = 25
	publishedField        = "publishDate"
	browserDownloadPrefix = "/app/files/download/"
	fileAPIPath           = "api/filestorage/files/download"
)

var publicFileID = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)

type Connector struct {
	client   *http.Client
	endpoint *url.URL
}

func New(client *http.Client, endpoint *url.URL) *Connector {
	return &Connector{client: client, endpoint: endpoint}
}

func (c *Connector) Capabilities() source.Capabilities {
	return source.Capabilities{PublishedNewestFirst: true}
}

func (c *Connector) List(ctx context.Context, query source.ListQuery) (source.ListPage, error) {
	page, err := source.PageNumber(query.Cursor)
	if err != nil {
		return source.ListPage{}, err
	}
	endpoint := c.endpoint.JoinPath("api/process/light/procedures/available")
	values := url.Values{
		"paging.page":         {strconv.Itoa(page)},
		"paging.size":         {strconv.Itoa(pageSize)},
		"sorting.key":         {publishedField},
		"sorting.direction":   {"desc"},
		"logic":               {"and"},
		"filters[0].field":    {"status"},
		"filters[0].operator": {"eq"},
		"filters[0].value":    {"1"},
	}
	if !query.PublishedSince.IsZero() {
		values.Set("filters[1].field", publishedField)
		values.Set("filters[1].operator", "gte")
		values.Set("filters[1].value", query.PublishedSince.UTC().Format(time.RFC3339))
	}
	endpoint.RawQuery = values.Encode()
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: endpoint})
	result := source.ListPage{Raw: raw.Data, MediaType: raw.MediaType}
	if err != nil {
		return result, err
	}

	var decoded struct {
		Items []listItem `json:"items"`
		Total int        `json:"totalCount"`
	}
	if err = json.Unmarshal(raw.Data, &decoded); err != nil || decoded.Items == nil {
		return result, errors.New("bidzaar returned an invalid list")
	}
	last := page*pageSize >= decoded.Total
	if !last && len(decoded.Items) == 0 {
		return result, errors.New("bidzaar ended the list before the reported total")
	}
	for _, item := range decoded.Items {
		if item.ID == "" || item.Number == "" {
			return result, errors.New("bidzaar returned a procedure without an ID or a number")
		}
		result.Observations = append(result.Observations, c.summary(item))
	}
	result.SetPageBoundary(page, last)

	return result, nil
}

func (c *Connector) Card(ctx context.Context, query source.CardQuery) (source.Card, error) {
	address := c.endpoint.JoinPath("app/process/light", url.PathEscape(query.Key.ExternalID))
	raw, _, err := source.Fetch(ctx, c.client, source.HTTPRequest{Method: http.MethodGet, URL: address})
	result := source.Card{Raw: []source.RawResponse{raw}}
	if err != nil {
		return result, err
	}
	root, err := source.ParseHTML(raw.Data)
	if err != nil {
		return result, err
	}

	for script := range source.Elements(root, "script") {
		if source.Attr(script, "id") != "bidzaar-state" {
			continue
		}
		result.Record, err = c.decodeState([]byte(source.NodeText(script)), query.Key.ExternalID, c.downloadLinks(root))
		return result, err
	}

	return result, errors.New("bidzaar public card has no initial procedure state")
}

func (c *Connector) Attachment(ctx context.Context, request source.AttachmentRequest) (source.AttachmentResult, error) {
	if address, parseErr := url.Parse(request.File.URL); parseErr == nil {
		request.File.URL = c.fileDownloadURL(address).String()
	}
	result, err := source.Download(ctx, c.client, request)
	if err != nil || result.NotModified {
		return result, err
	}

	reader := bufio.NewReaderSize(result.Body, 512)
	prefix, err := reader.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		_ = result.Body.Close()
		return source.AttachmentResult{}, fmt.Errorf("reading Bidzaar attachment prefix: %w", err)
	}
	mediaType, _, _ := mime.ParseMediaType(result.MediaType)
	prefix = bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte("\xef\xbb\xbf")))
	isHTML := mediaType == "text/html" || mediaType == "application/xhtml+xml" ||
		strings.HasPrefix(http.DetectContentType(prefix), "text/html")
	if isHTML && !declaredHTMLAttachment(request.File.Name, result.ContentDisposition) {
		_ = result.Body.Close()
		return source.AttachmentResult{}, source.ErrInvalidAttachmentContent
	}
	if mediaType == "" || mediaType == "application/octet-stream" {
		if detected := attachmentMediaType(result.ContentDisposition); detected != "" {
			result.MediaType = detected
		}
	}
	result.Body = struct {
		io.Reader
		io.Closer
	}{Reader: reader, Closer: result.Body}
	return result, nil
}

// The public page starts a separate request to this same-origin file API.
func (c *Connector) fileDownloadURL(address *url.URL) *url.URL {
	id, found := strings.CutPrefix(address.Path, browserDownloadPrefix)
	if !found || !publicFileID.MatchString(id) || address.Scheme != c.endpoint.Scheme ||
		address.Host != c.endpoint.Host || address.User != nil {

		return address
	}
	target := c.endpoint.JoinPath(fileAPIPath, id)
	target.RawQuery = ""
	if token := address.Query().Get("token"); token != "" {
		target.RawQuery = url.Values{"token": {token}}.Encode()
	}
	return target
}

func attachmentMediaType(contentDisposition string) string {
	disposition, parameters, err := mime.ParseMediaType(contentDisposition)
	if err != nil || disposition != "attachment" {
		return ""
	}
	extension := strings.ToLower(path.Ext(parameters["filename"]))
	switch extension {
	case ".doc":
		return "application/msword"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	default:
		return mime.TypeByExtension(extension)
	}
}

func declaredHTMLAttachment(name, contentDisposition string) bool {
	disposition, parameters, err := mime.ParseMediaType(contentDisposition)
	if err != nil || disposition != "attachment" {
		return false
	}
	return isHTMLName(name) && isHTMLName(parameters["filename"])
}

func isHTMLName(name string) bool {
	extension := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	return extension == ".html" || extension == ".htm"
}

func (c *Connector) summary(item listItem) entities.ProcurementSummary {
	deadline := source.ParseDate(item.Deadline)
	status := entities.ProcurementStatusUnknown
	switch item.Status {
	case 1:
		status = entities.ProcurementStatusOpen
	case 2: // Bidzaar is reviewing offers after submissions ended.
		status = entities.ProcurementStatusClosed
	case 3:
		if deadline != nil && !deadline.After(time.Now()) {
			status = entities.ProcurementStatusClosed
		}
	}

	return entities.ProcurementSummary{
		Key: entities.ProcurementKey{Source: ID, ExternalID: item.ID}, Number: item.Number, Title: item.Name,
		URL: c.endpoint.JoinPath("app/process/light", item.ID).String(), Status: status,
		OriginalStatus: strconv.Itoa(item.Status),
		PublishedAt:    source.ParseDate(item.Published), Deadline: deadline,
	}
}

func (c *Connector) decodeState(
	data []byte, id string, downloads map[string]string,
) (entities.ProcurementCard, error) {

	var state map[string]json.RawMessage
	if err := json.Unmarshal(data, &state); err != nil {
		return entities.ProcurementCard{}, fmt.Errorf("decoding Bidzaar page state: %w", err)
	}

	var matched procedureData
	var positions []position
	for _, raw := range state {
		var entry struct {
			Body json.RawMessage `json:"b"`
		}
		if json.Unmarshal(raw, &entry) != nil || len(entry.Body) == 0 {
			continue
		}
		switch entry.Body[0] {
		case '{':
			var candidate procedureData
			if json.Unmarshal(entry.Body, &candidate) == nil && candidate.ID == id && candidate.General.Number != "" {
				matched = candidate
			}
		case '[':
			var candidate []position
			if json.Unmarshal(entry.Body, &candidate) == nil && len(candidate) > 0 && candidate[0].isGoodsPosition() {
				positions = candidate
			}
		}
	}

	if matched.ID == "" {
		return entities.ProcurementCard{}, errors.New("bidzaar did not return the requested procedure")
	}
	return c.record(matched, positions, downloads), nil
}

func (c *Connector) record(
	data procedureData, positions []position, downloads map[string]string,
) entities.ProcurementCard {

	general := data.General
	card := entities.ProcurementCard{
		ProcurementSummary: c.summary(listItem{
			ID: data.ID, Number: general.Number, Name: general.Name, Status: general.Status,
			Published: general.Published, Deadline: data.Parameters.Deadline,
		}),
		Currency:            data.Parameters.Currency,
		AttachmentsComplete: true,
		Properties:          map[string]string{"description": general.Description},
	}
	card.UpdatedAt = source.ParseDate(general.Modified)
	if general.Archived {
		card.Status = entities.ProcurementStatusClosed
	}
	card.Files = c.appendFiles(card.Files, general.Files, downloads)

	var items []entities.ProcurementItem
	for _, line := range positions {
		item := entities.ProcurementItem{ID: line.ID, Name: line.Name, Unit: line.Unit, Description: line.Description}
		if line.Count != nil {
			count := line.Count.String()
			item.Quantity = &count
		}
		items = append(items, item)
		card.Files = c.appendFiles(card.Files, line.Files, downloads)
	}
	if len(items) > 0 {
		card.Lots = []entities.ProcurementLot{{ID: data.ID, Subject: card.Title, Items: items}}
	}

	return card
}

func (c *Connector) downloadLinks(root *html.Node) map[string]string {
	downloads := make(map[string]string)
	for link := range source.Elements(root, "a") {
		ref := source.Attr(link, "href")
		address, err := c.endpoint.Parse(ref)
		if err != nil || address.Scheme != c.endpoint.Scheme || address.Host != c.endpoint.Host || address.User != nil {
			continue
		}
		id, found := strings.CutPrefix(address.Path, browserDownloadPrefix)
		if found && id != "" && !strings.Contains(id, "/") {
			downloads[id] = c.fileDownloadURL(address).String()
		}
	}
	return downloads
}

func (c *Connector) appendFiles(
	files []entities.ProcurementFile, inputs []publicFile, downloads map[string]string,
) []entities.ProcurementFile {

	for _, input := range inputs {
		address := downloads[input.FileID]
		if address == "" && input.URL != "" {
			if parsed, err := c.endpoint.Parse(input.URL); err == nil {
				address = c.fileDownloadURL(parsed).String()
			}
		}
		id := input.ID
		if id == "" {
			id = input.FileID
		}
		if id != "" || address != "" {
			// Keep listed files with restricted access visible to qualification.
			files = append(files, entities.ProcurementFile{ID: id, Name: input.Name, URL: address})
		}
	}
	return files
}
