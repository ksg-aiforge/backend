package server

import (
	"net/http"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/grpc-ecosystem/grpc-gateway/v2/utilities"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
)

const tenderCountPath = "/api/v1/tenders/count"

func (s *TenderServer) registerTenderCountRoute(gateway *runtime.ServeMux, marshaler *frontendJSON) error {
	return gateway.HandlePath(http.MethodGet, tenderCountPath, func(
		writer http.ResponseWriter,
		request *http.Request,
		_ map[string]string,
	) {
		var input procurementv1.CountTendersRequest
		filter := &utilities.DoubleArray{Encoding: map[string]int{}}
		if err := runtime.PopulateQueryParameters(&input, request.URL.Query(), filter); err != nil {
			frontendError(
				request.Context(), nil, nil, writer, request,
				status.Error(codes.InvalidArgument, err.Error()),
			)
			return
		}
		response, err := s.CountTenders(request.Context(), &input)
		if err != nil {
			frontendError(request.Context(), nil, nil, writer, request, err)
			return
		}
		data, err := marshaler.Marshal(response)
		if err != nil {
			frontendError(
				request.Context(), nil, nil, writer, request,
				status.Error(codes.Internal, "encoding tender count"),
			)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write(append(data, '\n'))
	})
}
