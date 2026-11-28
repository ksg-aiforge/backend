package entities

import (
	"mime"
	"path"
	"strings"
	"unicode"
)

const procurementHTMLExtension = ".html"

// ResolveProcurementDownloadName chooses a safe filename without changing the source label.
func ResolveProcurementDownloadName(label, disposition, mediaType, originalURLName string) string {
	_, params, _ := mime.ParseMediaType(disposition)
	headerName := attachmentBaseName(params["filename"])
	label = attachmentBaseName(label)
	extension := ProcurementMediaExtension(mediaType)
	for _, name := range []string{headerName, label} {
		if ext := attachmentNameExtension(name); ext != "" &&
			(extension != procurementHTMLExtension || ext == procurementHTMLExtension || ext == ".htm") {

			return name
		}
	}
	if extension == procurementHTMLExtension {
		return ""
	}
	if original := attachmentNameExtension(originalURLName); original != "" &&
		original != procurementHTMLExtension && original != ".htm" {

		extension = original
	}
	if extension == "" {
		return ""
	}
	base := label
	if base == "" {
		base = headerName
	}
	if base == "" {
		base = "attachment"
	}
	return strings.TrimRight(base, ". ") + extension
}

func attachmentBaseName(name string) string {
	if strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	name = strings.TrimSpace(path.Base(strings.ReplaceAll(name, "\\", "/")))
	if name == "/" || strings.Trim(name, ". ") == "" {
		return ""
	}
	return name
}

func attachmentNameExtension(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if len(ext) < 2 || len(ext) > 12 || len(ext) == len(name) || ext[1] < 'a' || ext[1] > 'z' {
		return ""
	}
	for _, ch := range ext[2:] {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			return ""
		}
	}
	return ext
}

func ProcurementMediaExtension(mediaType string) string {
	mediaType, _, _ = mime.ParseMediaType(mediaType)
	switch mediaType {
	case "application/pdf":
		return ".pdf"
	case "application/msword":
		return ".doc"
	case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
		return ".docx"
	case "application/vnd.ms-excel":
		return ".xls"
	case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return ".xlsx"
	case "application/vnd.openxmlformats-officedocument.presentationml.presentation":
		return ".pptx"
	case "application/vnd.oasis.opendocument.spreadsheet":
		return ".ods"
	case "application/vnd.oasis.opendocument.text":
		return ".odt"
	case "message/rfc822":
		return ".eml"
	case "application/rtf", "text/rtf":
		return ".rtf"
	case "text/csv":
		return ".csv"
	case "text/plain":
		return ".txt"
	case "text/xml", "application/xml":
		return ".xml"
	case "text/html", "application/xhtml+xml":
		return procurementHTMLExtension
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/tiff":
		return ".tiff"
	default:
		return ""
	}
}
