package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"git.limits.run/ksg/ai_forge/backend/entities"
	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

const (
	tenderFilesPrefix = "/api/v1/tenders/"
	tenderFilePattern = tenderFilesPrefix + "{id}/files/{fileId}/"
	previewFileName   = "preview.pdf"
	originalFileName  = "original"
)

type TenderObjectReader interface {
	OpenProcurementObject(context.Context, string) (io.ReadSeekCloser, error)
}

func (s *TenderServer) registerTenderFileRoutes(gateway *runtime.ServeMux) error {
	for _, target := range []string{previewFileName, originalFileName} {
		err := gateway.HandlePath(http.MethodGet, tenderFilePattern+target, func(
			writer http.ResponseWriter, request *http.Request, params map[string]string,
		) {

			s.serveTenderFile(writer, request, params, target == previewFileName)
		})
		if err != nil {
			return fmt.Errorf("registering tender file route %s: %w", target, err)
		}
	}
	return nil
}

func tenderFileProto(id string, file manager.TenderFile, serveFiles bool) *procurementv1.TenderFile {
	view := &procurementv1.TenderFile{Id: file.ID, Name: file.Name, Url: file.URL}
	if !serveFiles || file.ID == "" {
		return view
	}
	state := string(file.PreviewState)
	if state != "" {
		view.PreviewState = &state
	}
	path := tenderFilesPrefix + url.PathEscape(id) + "/files/" + url.PathEscape(file.ID) + "/"
	if file.HasOriginal {
		original := path + originalFileName
		view.OriginalUrl = &original
	}
	if file.PreviewState == entities.TenderPreviewReady && file.OriginalHash != "" {
		preview := path + previewFileName + "?v=" + url.QueryEscape(file.OriginalHash)
		view.PreviewUrl = &preview
	}
	return view
}

func (s *TenderServer) serveTenderFile(
	writer http.ResponseWriter, request *http.Request, params map[string]string, preview bool,
) {

	ctx := request.Context()
	if s.objects == nil {
		frontendError(ctx, nil, nil, writer, request, status.Error(codes.Unavailable, "tender files unavailable"))
		return
	}
	file, found, err := s.reader.GetFile(ctx, s.now().UTC(), params["id"], params["fileId"])
	if err != nil {
		frontendError(ctx, nil, nil, writer, request, status.Error(codes.Internal, "reading tender file"))
		return
	}
	object := file.Original
	if preview {
		object = file.Preview
		if file.OriginalHash == "" || request.URL.Query().Get("v") != file.OriginalHash {
			object = nil
		}
	}
	if !found || object == nil || object.Key == "" {
		frontendError(ctx, nil, nil, writer, request, status.Error(codes.NotFound, "tender file not found"))
		return
	}
	content, err := s.objects.OpenProcurementObject(ctx, object.Key)
	if err != nil {
		code := codes.Unavailable
		if errors.Is(err, storage.ErrProcurementObjectNotFound) {
			code = codes.NotFound
		}
		frontendError(ctx, nil, nil, writer, request, status.Error(code, "tender file unavailable"))
		return
	}
	defer content.Close()
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	name := previewFileName
	if preview {
		writer.Header().Set("Content-Type", "application/pdf")
	} else {
		name = originalDownloadName(file.File.Name, *object)
		media, _, parseErr := mime.ParseMediaType(object.MediaType)
		if parseErr != nil {
			media = "application/octet-stream"
		}
		writer.Header().Set("Content-Type", media)
		writer.Header().
			Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	http.ServeContent(writer, request, name, time.Time{}, content)
}

func originalDownloadName(label string, object entities.ProcurementObject) string {
	name := entities.ResolveProcurementDownloadName(label,
		mime.FormatMediaType("attachment", map[string]string{"filename": object.DownloadName}), object.MediaType, "")
	if name == "" {
		return "attachment"
	}
	return name
}
