package attachmentname

import (
	"errors"
	"path"
	"strings"
	"unicode"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source/roseltorg"
)

const htmlExtension = ".html"

func Resolve(
	file entities.ProcurementFile, object entities.ProcurementObject, supports func(string) bool,
) (string, error) {

	name, err := savedName(file.Name, object.DownloadName, supports)
	if err != nil {
		return "", err
	}
	ext := strings.ToLower(path.Ext(name))
	mediaExt := entities.ProcurementMediaExtension(object.MediaType)
	if supports(ext) && len(ext) != len(name) {
		if mediaExt == htmlExtension && ext != htmlExtension && ext != ".htm" {
			return "", errors.New("HTML response is not the named document")
		}
		return name, nil
	}
	return nameFromMetadata(name, ext, mediaExt, file.URL, supports)
}

func savedName(label, downloadName string, supports func(string) bool) (string, error) {
	if supports(strings.ToLower(path.Ext(downloadName))) {
		label = downloadName
	}
	if strings.ContainsFunc(label, unicode.IsControl) {
		return "", errors.New("invalid attachment name")
	}
	name := strings.TrimSpace(path.Base(strings.ReplaceAll(label, "\\", "/")))
	if name == "" || name == "." || name == "/" || name == ".." {
		name = "attachment"
	}
	return name, nil
}

func nameFromMetadata(name, ext, mediaExt, rawURL string, supports func(string) bool) (string, error) {
	if mediaExt == htmlExtension {
		return "", errors.New("HTML attachment requires an explicit file name")
	}
	originalExt := strings.ToLower(path.Ext(roseltorg.DownloadName(rawURL)))
	switch originalExt {
	case ".jpeg":
		originalExt = ".jpg"
	case ".htm":
		originalExt = htmlExtension
	}
	if originalExt != htmlExtension && supports(originalExt) {
		mediaExt = originalExt
	}
	if !supports(mediaExt) {
		return "", errors.New("unsupported attachment format")
	}
	if len(ext) == len(name) {
		name = "attachment"
	}
	return name + mediaExt, nil
}
