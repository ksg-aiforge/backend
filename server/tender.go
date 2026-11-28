//nolint:goconst // Enum strings intentionally mirror the frontend wire schema.
package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"git.limits.run/ksg/ai_forge/backend/entities"
	procurementv1 "git.limits.run/ksg/ai_forge/backend/gen/procurement/v1"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/storage"
)

type TenderReader interface {
	ExportRows(context.Context, time.Time, manager.TenderReadQuery) ([]manager.TenderExportRow, error)
	List(context.Context, time.Time, manager.TenderReadQuery) (manager.TenderReadResult, error)
	Count(context.Context, time.Time, manager.TenderReadQuery) (int32, error)
	Get(context.Context, time.Time, string) (manager.TenderDetail, bool, error)
	GetFile(context.Context, time.Time, string, string) (entities.TenderReadFile, bool, error)
	ListComments(context.Context, time.Time, string) ([]manager.TenderFeedEntry, bool, error)
	AddComment(context.Context, time.Time, string, string, string) (manager.TenderDetail, bool, error)
}

type TenderServer struct {
	procurementv1.UnimplementedTenderAPIServer

	reader  TenderReader
	objects TenderObjectReader
	now     func() time.Time
}

func NewTenderServer(reader TenderReader, objects TenderObjectReader, now func() time.Time) *TenderServer {
	if now == nil {
		now = time.Now
	}
	return &TenderServer{reader: reader, objects: objects, now: now}
}

func (s *TenderServer) CountTenders(
	ctx context.Context,
	request *procurementv1.CountTendersRequest,
) (*procurementv1.CountTendersResponse, error) {

	query, err := tenderCountQuery(request)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	total, err := s.reader.Count(ctx, s.now().UTC(), query)
	if err != nil {
		return nil, status.Error(codes.Internal, "counting tenders")
	}
	return &procurementv1.CountTendersResponse{Total: total}, nil
}

func (s *TenderServer) Ping(
	context.Context,
	*procurementv1.PingRequest,
) (*procurementv1.PingResponse, error) {

	return &procurementv1.PingResponse{Now: timestamppb.New(s.now().UTC())}, nil
}

func (s *TenderServer) ListTenders(
	ctx context.Context,
	request *procurementv1.ListTendersRequest,
) (*procurementv1.ListTendersResponse, error) {

	query, err := tenderReadQuery(request)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	result, err := s.reader.List(ctx, s.now().UTC(), query)
	if err != nil {
		if errors.Is(err, storage.ErrInvalidPageToken) {
			return nil, status.Error(codes.InvalidArgument, storage.ErrInvalidPageToken.Error())
		}
		return nil, status.Error(codes.Internal, "reading tenders")
	}
	items := make([]*procurementv1.Tender, 0, len(result.Items))
	for i := range result.Items {
		items = append(items, tenderProto(result.Items[i]))
	}
	sources := make([]*procurementv1.SourceStatus, 0, len(result.Sources))
	for _, source := range result.Sources {
		sources = append(sources, &procurementv1.SourceStatus{
			Source: source.Source, Ok: source.OK, Error: source.Error,
		})
	}
	var nextPageToken *string
	if result.NextPageToken != "" {
		nextPageToken = &result.NextPageToken
	}
	return &procurementv1.ListTendersResponse{
		Items: items, UpdatedAt: timestamppb.New(result.UpdatedAt.UTC()),
		Sources: sources, Now: timestamppb.New(result.Now.UTC()), NextPageToken: nextPageToken,
	}, nil
}

func (s *TenderServer) GetTender(
	ctx context.Context,
	request *procurementv1.GetTenderRequest,
) (*procurementv1.TenderDetail, error) {

	if request.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "tender ID is required")
	}
	detail, found, err := s.reader.Get(ctx, s.now().UTC(), request.GetId())
	if err != nil {
		return nil, status.Error(codes.Internal, "reading tender")
	}
	if !found {
		return nil, status.Error(codes.NotFound, "tender not found")
	}
	return tenderDetailProto(detail, s.objects != nil), nil
}

func (s *TenderServer) ListComments(
	ctx context.Context, request *procurementv1.ListCommentsRequest,
) (*procurementv1.ListCommentsResponse, error) {

	if request.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "tender ID is required")
	}
	entries, found, err := s.reader.ListComments(ctx, s.now().UTC(), request.GetId())
	if err != nil {
		return nil, status.Error(codes.Internal, "reading tender comments")
	}
	if !found {
		return nil, status.Error(codes.NotFound, "tender not found")
	}
	return &procurementv1.ListCommentsResponse{Items: feedEntriesProto(entries)}, nil
}

func (s *TenderServer) AddComment(
	ctx context.Context, request *procurementv1.AddCommentRequest,
) (*procurementv1.TenderDetail, error) {

	if request.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "tender ID is required")
	}
	text := strings.TrimSpace(request.GetText())
	if text == "" {
		return nil, status.Error(codes.InvalidArgument, "comment text is required")
	}
	author := UserName(ctx)
	if author == "" {
		author = defaultDemoUserName
	}
	detail, found, err := s.reader.AddComment(ctx, s.now().UTC(), request.GetId(), text, author)
	if err != nil {
		return nil, status.Error(codes.Internal, "adding tender comment")
	}
	if !found {
		return nil, status.Error(codes.NotFound, "tender not found")
	}
	return tenderDetailProto(detail, s.objects != nil), nil
}

func tenderReadQuery(request *procurementv1.ListTendersRequest) (manager.TenderReadQuery, error) {
	if request == nil {
		request = &procurementv1.ListTendersRequest{}
	}
	if err := validateTenderValues(request); err != nil {
		return manager.TenderReadQuery{}, err
	}
	page, pageSize := int(request.GetPage()), int(request.GetPageSize())
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = 50
	}
	query := manager.TenderReadQuery{
		Text: strings.TrimSpace(request.GetQ()), Sources: request.GetSource(), Statuses: request.GetStatus(),
		Scores: request.GetScore(), Vendors: request.GetVendor(), NMCMin: request.NmcMin, NMCMax: request.NmcMax,
		IncludeArchived: request.GetIncludeArchived(), Page: page, PageSize: pageSize,
		HideUnmatchedProducts:      request.GetHideUnmatchedProducts(),
		IncludeUnconfirmedSoftware: request.GetIncludeUnconfirmedSoftware(),
		PageToken:                  request.GetPageToken(),
	}
	if request.GetDeadlineFrom() != "" {
		query.DeadlineFrom = &request.DeadlineFrom
	}
	if request.GetDeadlineTo() != "" {
		query.DeadlineTo = &request.DeadlineTo
	}
	if request.GetSort() != "" {
		key, direction, ok := strings.Cut(request.GetSort(), ":")
		if !ok {
			return manager.TenderReadQuery{}, errors.New("sort must be key:direction")
		}
		query.Sort = manager.TenderSort{Key: key, Direction: direction}
	}
	return query, nil
}

func tenderCountQuery(request *procurementv1.CountTendersRequest) (manager.TenderReadQuery, error) {
	if request == nil {
		request = &procurementv1.CountTendersRequest{}
	}
	query, err := tenderReadQuery(&procurementv1.ListTendersRequest{
		Q: request.GetQ(), Source: request.GetSource(), Status: request.GetStatus(), Score: request.GetScore(),
		Vendor: request.GetVendor(), DeadlineFrom: request.GetDeadlineFrom(), DeadlineTo: request.GetDeadlineTo(),
		NmcMin: request.NmcMin, NmcMax: request.NmcMax, IncludeArchived: request.GetIncludeArchived(),
		HideUnmatchedProducts:      request.GetHideUnmatchedProducts(),
		IncludeUnconfirmedSoftware: request.GetIncludeUnconfirmedSoftware(),
	})
	if err != nil {
		return manager.TenderReadQuery{}, err
	}
	query.Page, query.PageSize, query.PageToken = 0, 0, ""
	query.Sort = manager.TenderSort{}
	return query, nil
}

//nolint:gocognit // Validation follows the public query contract field by field.
func validateTenderValues(request *procurementv1.ListTendersRequest) error {
	if request.GetPage() < 0 || request.GetPageSize() < 0 || request.GetPageSize() > 10_000 {
		return errors.New("invalid pagination")
	}
	if invalidAmount(request.NmcMin) || invalidAmount(request.NmcMax) {
		return errors.New("NMC bounds must be finite non-negative numbers")
	}
	if request.NmcMin != nil && request.NmcMax != nil && request.GetNmcMin() > request.GetNmcMax() {
		return errors.New("nmcMin cannot exceed nmcMax")
	}
	if err := validateValues("source", request.GetSource(), []string{
		"tektorg", "click", "bidzaar", "rts", "mosreg", "sber", "roseltorg", "fabrikant", "b2bcenter",
	}); err != nil {
		return err
	}
	if err := validateValues("status", request.GetStatus(), []string{
		"processing", "new", "excluded", "quote_ready", "submitted", "won", "lost", "declined",
	}); err != nil {
		return err
	}
	if err := validateValues("score", request.GetScore(), []string{"0", "1", "2", "3", "4", "5", "none"}); err != nil {
		return err
	}
	if err := validateValues("vendor", request.GetVendor(), []string{
		"astra_rusbitech", "contentai", "cryptopro", "cyberprotect", "drweb", "kaspersky", "pro32",
		"usergate", "yandex", "basalt_spo", "positive_technologies", "redsoft", "other",
	}); err != nil {
		return err
	}
	for _, value := range []string{request.GetDeadlineFrom(), request.GetDeadlineTo()} {
		if value == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", value); err != nil {
			if _, timeErr := time.Parse(time.RFC3339Nano, value); timeErr != nil {
				return fmt.Errorf("invalid deadline %q", value)
			}
		}
	}
	if request.GetSort() != "" {
		key, direction, ok := strings.Cut(request.GetSort(), ":")
		if !ok || !contains([]string{
			"score", "deadline", "nmc", "offer", "published", "title", "vendor", "customer", "source", "status",
		}, key) || !contains([]string{"asc", "desc"}, direction) {

			return errors.New("invalid sort")
		}
	}
	return nil
}

func invalidAmount(value *float64) bool {
	return value != nil && (math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0)
}

func validateValues(name string, values, allowed []string) error {
	for _, value := range values {
		if !contains(allowed, value) {
			return fmt.Errorf("invalid %s %q", name, value)
		}
	}
	return nil
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func tenderProto(item manager.TenderSummary) *procurementv1.Tender {
	listings := make([]*procurementv1.Listing, 0, len(item.Listings))
	for _, listing := range item.Listings {
		listings = append(listings, &procurementv1.Listing{
			Source: listing.Source, Number: listing.Number, Url: listing.URL,
		})
	}
	conditions := make([]*procurementv1.AdmissionCondition, 0, len(item.Admission.Conditions))
	for _, condition := range item.Admission.Conditions {
		conditions = append(conditions, &procurementv1.AdmissionCondition{
			Code: condition.Code, Verdict: condition.Verdict, Note: condition.Note,
		})
	}
	scoreConditions := make([]*procurementv1.ScoreCondition, 0, len(item.ScoreConditions))
	for _, condition := range item.ScoreConditions {
		scoreConditions = append(scoreConditions, &procurementv1.ScoreCondition{
			Code: condition.Code, Verdict: condition.Verdict, Note: condition.Note,
		})
	}
	var decision *procurementv1.Decision
	if item.Decision != nil {
		decision = decisionProto(*item.Decision)
	}
	var productState *string
	if item.ProductState != "" {
		value := string(item.ProductState)
		productState = &value
	}
	return &procurementv1.Tender{
		Id:       item.ID,
		Listings: listings,
		Title:    item.Title,
		Customer: &procurementv1.Customer{
			Name:   item.Customer.Name,
			Inn:    item.Customer.INN,
			Region: item.Customer.Region,
		},
		Nmc:                &procurementv1.Nmc{AmountRub: item.NMC.AmountRub, State: item.NMC.State, Vat: item.NMC.VAT},
		PublishedAt:        timestamppb.New(item.PublishedAt.UTC()),
		DeadlineAt:         timestamppb.New(item.DeadlineAt.UTC()),
		DeadlineTzVerified: item.DeadlineTZVerified,
		MayExtend:          item.MayExtend,
		Status:             item.Status,
		Archived:           item.Archived,
		Decision:           decision,
		Admission: &procurementv1.Admission{
			State:      item.Admission.State,
			Reason:     item.Admission.Reason,
			Conditions: conditions,
		},
		Score:            int32Pointer(item.Score),
		ScoreConditions:  scoreConditions,
		ScoreExplanation: item.ScoreExplanation,
		Payment: &procurementv1.Payment{
			Kind:  item.Payment.Kind,
			Days:  int32Pointer(item.Payment.Days),
			Basis: item.Payment.Basis,
		},
		LotNumber:            item.LotNumber,
		OfferValidityDays:    int32Pointer(item.OfferValidityDays),
		RequiredDeliveryDays: int32Pointer(item.RequiredDeliveryDays),
		QuotePrep:            item.QuotePrep,
		Recommendation:       item.Recommendation,
		Risks:                item.Risks,
		Vendors:              item.Vendors,
		PaymentTerms:         item.PaymentTerms,
		ContractFormat:       item.ContractFormat,
		HasTechSpec:          item.HasTechSpec,
		SmbOnly:              item.SMBOnly,
		SimplifiedSubmission: item.SimplifiedSubmission,
		CommentsCount:        boundedInt32(item.CommentsCount),
		OfferRub:             item.OfferRub,
		ProductState:         productState,
	}
}

func tenderDetailProto(detail manager.TenderDetail, serveFiles bool) *procurementv1.TenderDetail {
	items := make([]*procurementv1.TenderItem, 0, len(detail.Items))
	for _, item := range detail.Items {
		view := &procurementv1.TenderItem{Name: item.Name, Qty: item.Qty, Unit: item.Unit}
		if item.CatalogMatch != nil {
			view.CatalogMatch = &procurementv1.CatalogMatch{
				Sku: item.CatalogMatch.SKU, Name: item.CatalogMatch.Name, PriceRub: item.CatalogMatch.PriceRub,
			}
		}
		items = append(items, view)
	}
	files := make([]*procurementv1.TenderFile, 0, len(detail.Files))
	for _, file := range detail.Files {
		files = append(files, tenderFileProto(detail.ID, file, serveFiles))
	}
	history := make([]*procurementv1.Decision, 0, len(detail.DecisionHistory))
	for _, decision := range detail.DecisionHistory {
		history = append(history, decisionProto(decision))
	}
	return &procurementv1.TenderDetail{
		Tender: tenderProto(detail.TenderSummary), Items: items, Files: files,
		Proposal: proposalProto(detail.Proposal), Comments: feedEntriesProto(detail.Comments), DecisionHistory: history,
		Now: timestamppb.New(detail.Now.UTC()),
	}
}

func feedEntriesProto(entries []manager.TenderFeedEntry) []*procurementv1.FeedEntry {
	comments := make([]*procurementv1.FeedEntry, 0, len(entries))
	for _, comment := range entries {
		view := &procurementv1.FeedEntry{
			Id: comment.ID, Kind: comment.Kind, AuthorName: comment.AuthorName,
			CreatedAt: timestamppb.New(comment.CreatedAt.UTC()), Text: comment.Text,
			FromStatus: comment.FromStatus, ToStatus: comment.ToStatus,
		}
		if comment.EditedAt != nil {
			view.EditedAt = timestamppb.New(comment.EditedAt.UTC())
		}
		comments = append(comments, view)
	}
	return comments
}

func proposalProto(proposal manager.TenderProposal) *procurementv1.Proposal {
	view := &procurementv1.Proposal{System: proposalDraftProto(proposal.System)}
	if proposal.Saved != nil {
		view.Saved = &procurementv1.SavedProposal{
			Proposal: proposalDraftProto(proposal.Saved.TenderProposalDraft),
			SavedAt:  timestamppb.New(proposal.Saved.SavedAt.UTC()),
		}
	}
	return view
}

func proposalDraftProto(draft manager.TenderProposalDraft) *procurementv1.ProposalDraft {
	rows := make([]*procurementv1.ProposalRow, 0, len(draft.Rows))
	for _, row := range draft.Rows {
		rows = append(rows, &procurementv1.ProposalRow{
			Id: row.ID, Sku: row.SKU, Name: row.Name, Qty: row.Qty, PriceRub: row.PriceRub,
			VatRate: boundedInt32(row.VATRate), ManualCheck: row.ManualCheck, ManualCheckNote: row.ManualCheckNote,
		})
	}
	return &procurementv1.ProposalDraft{
		Rows: rows, Payment: draft.Payment, DeliveryDate: draft.DeliveryDate, ValidUntil: draft.ValidUntil,
	}
}

func decisionProto(decision manager.TenderDecision) *procurementv1.Decision {
	return &procurementv1.Decision{
		Value: decision.Value, Reason: decision.Reason, At: timestamppb.New(decision.At.UTC()), By: decision.By,
	}
}

func int32Pointer(value *int) *int32 {
	if value == nil {
		return nil
	}
	converted := boundedInt32(*value)
	return &converted
}

func boundedInt32(value int) int32 {
	value = min(max(value, math.MinInt32), math.MaxInt32)
	return int32(value) //nolint:gosec // The value is clamped to the int32 range above.
}
