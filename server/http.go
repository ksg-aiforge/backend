//nolint:goconst // Route and JSON field names intentionally mirror the public HTTP contract.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
)

func NewHandler(
	ctx context.Context,
	service *TenderServer,
	grpcServer *grpc.Server,
	allowedOrigins []string,
	defaultUserName string,
) (http.Handler, error) {

	marshaler := &frontendJSON{JSONPb: runtime.JSONPb{
		MarshalOptions:   protojson.MarshalOptions{UseProtoNames: false, EmitUnpopulated: true},
		UnmarshalOptions: protojson.UnmarshalOptions{DiscardUnknown: false},
	}}
	gateway := runtime.NewServeMux(
		runtime.WithMarshalerOption(runtime.MIMEWildcard, marshaler),
		runtime.WithErrorHandler(frontendError),
	)
	if err := procurementv1.RegisterTenderAPIHandlerServer(ctx, gateway, service); err != nil {
		return nil, err
	}
	if err := service.registerTenderCountRoute(gateway, marshaler); err != nil {
		return nil, err
	}
	if err := gateway.HandlePath(http.MethodGet, tenderExportPath, service.exportTendersXLSX); err != nil {
		return nil, fmt.Errorf("registering tender export route: %w", err)
	}
	if err := service.registerTenderFileRoutes(gateway); err != nil {
		return nil, err
	}
	gatewayHandler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if knownStub(request.Method, request.URL.Path) {
			writeError(writer, http.StatusNotImplemented, "not_implemented", "method is not implemented")
			return
		}
		gateway.ServeHTTP(writer, request)
	})
	rest := corsHandler(allowedOrigins, userNameHandler(defaultUserName, gatewayHandler))
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.ProtoMajor == 2 && strings.HasPrefix(request.Header.Get("Content-Type"), "application/grpc") {
			grpcServer.ServeHTTP(writer, request)
			return
		}
		rest.ServeHTTP(writer, request)
	}), nil
}

const defaultDemoUserName = "Менеджер"

type userNameContextKey struct{}

// UserName returns the decoded demo-user name attached at the HTTP boundary.
func UserName(ctx context.Context) string {
	value, _ := ctx.Value(userNameContextKey{}).(string)
	return value
}

func userNameHandler(defaultName string, next http.Handler) http.Handler {
	if strings.TrimSpace(defaultName) == "" {
		defaultName = defaultDemoUserName
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		name := defaultName
		if encoded := request.Header.Get("X-User-Name"); encoded != "" {
			decoded, err := url.QueryUnescape(encoded)
			if err != nil || !utf8.ValidString(decoded) || strings.TrimSpace(decoded) == "" {
				writeError(writer, http.StatusBadRequest, "invalid_argument", "invalid X-User-Name")
				return
			}
			name = decoded
		}
		next.ServeHTTP(writer, request.WithContext(context.WithValue(
			request.Context(),
			userNameContextKey{},
			name,
		)))
	})
}

type frontendJSON struct {
	runtime.JSONPb
}

func (m *frontendJSON) Marshal(value any) ([]byte, error) {
	if comments, ok := value.(*procurementv1.ListCommentsResponse); ok {
		// Keep an empty items array and omit timestamps that have not been set.
		return (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(comments)
	}
	raw, err := m.JSONPb.Marshal(value)
	if err != nil {
		return nil, err
	}
	switch value.(type) {
	case *procurementv1.ListTendersResponse, *procurementv1.TenderDetail:
		var object map[string]any
		if err = json.Unmarshal(raw, &object); err != nil {
			return nil, err
		}
		if _, ok := value.(*procurementv1.ListTendersResponse); ok {
			fillListJSON(object)
		} else {
			fillDetailJSON(object)
		}
		return json.Marshal(object)
	default:
		return raw, nil
	}
}

func (m *frontendJSON) NewEncoder(writer io.Writer) runtime.Encoder {
	return runtime.EncoderFunc(func(value any) error {
		data, err := m.Marshal(value)
		if err != nil {
			return err
		}
		_, err = writer.Write(append(data, '\n'))
		return err
	})
}

func fillListJSON(object map[string]any) {
	delete(object, "total")
	items, _ := object["items"].([]any)
	if items == nil {
		items = []any{}
		object["items"] = items
	}
	for _, item := range items {
		if row, ok := item.(map[string]any); ok {
			fillTenderJSON(row)
		}
	}
	if object["sources"] == nil {
		object["sources"] = []any{}
	}
}

func fillDetailJSON(object map[string]any) {
	tender, _ := object["tender"].(map[string]any)
	delete(object, "tender")
	if tender == nil {
		tender = map[string]any{}
	}
	fillTenderJSON(tender)
	for key, value := range object {
		tender[key] = value
	}
	for _, key := range []string{"items", "files", "comments", "decisionHistory"} {
		if tender[key] == nil {
			tender[key] = []any{}
		}
	}
	items, _ := tender["items"].([]any)
	for _, item := range items {
		if row, ok := item.(map[string]any); ok && row["catalogMatch"] == nil {
			delete(row, "catalogMatch")
		}
	}
	proposal, _ := tender["proposal"].(map[string]any)
	if proposal == nil {
		proposal = map[string]any{}
		tender["proposal"] = proposal
	}
	if _, present := proposal["saved"]; !present {
		proposal["saved"] = nil
	}
	system, _ := proposal["system"].(map[string]any)
	if system == nil {
		system = map[string]any{"rows": []any{}}
		proposal["system"] = system
	}
	if system["rows"] == nil {
		system["rows"] = []any{}
	}
	for _, key := range []string{"payment", "deliveryDate", "validUntil"} {
		if _, present := system[key]; !present {
			system[key] = nil
		}
	}
	for key := range object {
		delete(object, key)
	}
	for key, value := range tender {
		object[key] = value
	}
}

func fillTenderJSON(tender map[string]any) {
	for _, key := range []string{
		"decision", "score", "lotNumber", "offerValidityDays", "requiredDeliveryDays", "paymentTerms",
		"hasTechSpec", "smbOnly", "simplifiedSubmission", "offerRub",
	} {
		if _, present := tender[key]; !present {
			tender[key] = nil
		}
	}
	for _, key := range []string{"listings", "scoreConditions", "risks", "vendors"} {
		if tender[key] == nil {
			tender[key] = []any{}
		}
	}
	nmc, _ := tender["nmc"].(map[string]any)
	if nmc != nil {
		if _, present := nmc["amountRub"]; !present {
			nmc["amountRub"] = nil
		}
	}
	payment, _ := tender["payment"].(map[string]any)
	if payment != nil {
		if _, present := payment["days"]; !present {
			payment["days"] = nil
		}
	}
	admission, _ := tender["admission"].(map[string]any)
	if admission != nil {
		delete(admission, "evaluationState")
		if admission["conditions"] == nil {
			admission["conditions"] = []any{}
		}
	}
}

func frontendError(
	_ context.Context,
	_ *runtime.ServeMux,
	_ runtime.Marshaler,
	writer http.ResponseWriter,
	_ *http.Request,
	err error,
) {

	grpcStatus := status.Convert(err)
	httpStatus := runtime.HTTPStatusFromCode(grpcStatus.Code())
	code := grpcCode(grpcStatus.Code())
	message := grpcStatus.Message()
	if grpcStatus.Code() == codes.Internal {
		message = "internal server error"
	}
	writeError(writer, httpStatus, code, message)
}

func grpcCode(code codes.Code) string {
	//nolint:exhaustive // Unknown future gRPC codes retain their canonical lower-case name.
	switch code {
	case codes.InvalidArgument:
		return "invalid_argument"
	case codes.NotFound:
		return "not_found"
	case codes.PermissionDenied:
		return "forbidden"
	case codes.Aborted:
		return "aborted"
	case codes.Unimplemented:
		return "not_implemented"
	case codes.Internal:
		return "internal"
	default:
		return strings.ToLower(code.String())
	}
}

func writeError(writer http.ResponseWriter, statusCode int, code, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(statusCode)
	_ = json.NewEncoder(writer).Encode(map[string]string{"code": code, "message": message})
}

func corsHandler(allowed []string, next http.Handler) http.Handler {
	allowAll := len(allowed) == 0
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, origin := range allowed {
		allowedSet[origin] = struct{}{}
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		origin := request.Header.Get("Origin")
		_, permitted := allowedSet[origin]
		if origin != "" && (allowAll || permitted) {
			if allowAll {
				writer.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				writer.Header().Set("Access-Control-Allow-Origin", origin)
				writer.Header().Add("Vary", "Origin")
			}
			writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-User-Name")
			if request.URL.Path == tenderExportPath {
				writer.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
			}
		}
		if request.Method == http.MethodOptions {
			writer.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(writer, request)
	})
}

func knownStub(method, path string) bool {
	if method == http.MethodGet && (path == "/api/v1/me" || path == "/api/v1/vendors" ||
		path == "/api/v1/stats/vendors" ||
		path == "/api/v1/tenders/deadlines" || knownCatalogRead(path)) {

		return true
	}
	if method == http.MethodPost && path == "/api/v1/tenders" {
		return true
	}
	if !strings.HasPrefix(path, "/api/v1/tenders/") {
		return false
	}
	rest := strings.TrimPrefix(path, "/api/v1/tenders/")
	segments := strings.Split(rest, "/")
	if len(segments) == 1 {
		return method == http.MethodDelete
	}
	if len(segments) == 2 {
		switch segments[1] {
		case "status", "decision":
			return method == http.MethodPost
		case "proposal":
			return method == http.MethodPut || method == http.MethodGet
		case "transitions":
			return method == http.MethodGet
		case "reanalyze":
			return method == http.MethodPost
		}
	}
	if len(segments) == 3 {
		if segments[1] == "comments" {
			return method == http.MethodPatch || method == http.MethodDelete
		}
		if segments[1] == "files" {
			return method == http.MethodPut
		}
		return segments[1] == "proposal" && segments[2] == "render" && method == http.MethodPost
	}
	return false
}

func knownCatalogRead(path string) bool {
	const prefix = "/api/v1/catalog/items"
	if path == prefix {
		return true
	}
	item, found := strings.CutPrefix(path, prefix+"/")
	return found && item != "" && !strings.Contains(item, "/")
}
