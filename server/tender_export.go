package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/grpc-ecosystem/grpc-gateway/v2/utilities"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
)

const (
	tenderExportPath    = "/api/v1/tenders/export.xlsx"
	tenderExportColumns = "score,title,vendors,customer,source,deadline,nmc,offer,status"
	tenderXLSXMediaType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
)

func (s *TenderServer) exportTendersXLSX(writer http.ResponseWriter, request *http.Request, _ map[string]string) {
	ctx := request.Context()
	query, includeProducts, err := tenderExportQuery(request.URL.RawQuery)
	if err != nil {
		frontendError(ctx, nil, nil, writer, request, status.Error(codes.InvalidArgument, err.Error()))
		return
	}
	now := s.now().UTC()
	rows, err := s.reader.ExportRows(ctx, now, query)
	if err != nil {
		frontendError(ctx, nil, nil, writer, request, tenderExportError(err))
		return
	}
	workbook, err := tenderWorkbook(ctx, rows, includeProducts)
	if err != nil {
		frontendError(ctx, nil, nil, writer, request, tenderExportError(err))
		return
	}
	writer.Header().Set("Content-Type", tenderXLSXMediaType)
	writer.Header().
		Set("Content-Disposition", "attachment; filename=zayavki-"+tenderMoscowTime(now).Format("2006-01-02")+".xlsx")
	writer.Header().Set("Content-Length", strconv.Itoa(len(workbook)))
	writer.Header().Set("Cache-Control", "no-store")
	//nolint:gosec // The generated ZIP workbook is served as an XLSX attachment.
	_, _ = writer.Write(workbook)
}

func tenderExportError(err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return status.FromContextError(err).Err()
	default:
		return status.Error(codes.Internal, "exporting tenders")
	}
}

func tenderExportQuery(raw string) (manager.TenderReadQuery, bool, error) {
	params, err := url.ParseQuery(raw)
	if err != nil {
		return manager.TenderReadQuery{}, false, fmt.Errorf("parsing export query: %w", err)
	}
	for _, key := range [...]string{"page", "pageSize", "page_size", "pageToken", "page_token"} {
		if params.Has(key) {
			return manager.TenderReadQuery{}, false, errors.New("pagination is not supported by tender export")
		}
	}
	includeProducts := false
	if columns, ok := params["columns"]; ok {
		includeProducts = len(columns) == 1 && columns[0] == tenderExportColumns+",products"
		if !includeProducts && (len(columns) != 1 || columns[0] != tenderExportColumns) {
			return manager.TenderReadQuery{}, false, errors.New("invalid export columns")
		}
	}
	params.Del("columns")
	wire := &procurementv1.ListTendersRequest{}
	if err = runtime.PopulateQueryParameters(wire, params, &utilities.DoubleArray{}); err != nil {
		return manager.TenderReadQuery{}, false, fmt.Errorf("decoding export filters: %w", err)
	}
	query, err := tenderReadQuery(wire)
	return query, includeProducts, err
}
