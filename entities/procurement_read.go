package entities

import "time"

type TenderPreviewState string

const (
	TenderPreviewPending     TenderPreviewState = "pending"
	TenderPreviewReady       TenderPreviewState = "ready"
	TenderPreviewUnavailable TenderPreviewState = "unavailable"
)

type TenderReadFile struct {
	FileKey      string
	File         ProcurementFile
	OriginalHash string
	Original     *ProcurementObject
	Preview      *ProcurementObject
	PreviewState TenderPreviewState
}

// ProcurementReadProcedure is the current relational projection used by the public read API.
type ProcurementReadProcedure struct {
	Key                  ProcurementKey
	Card                 ProcurementCard
	CardVersion          string
	InputVersion         string
	QualificationVersion string
	Admissions           []QualificationAdmission
	QualificationPending bool
	CardChanged          bool
	CardUnavailable      bool
	SeparateLots         bool
	LastSeen             time.Time
	Vendors              map[string][]string
	Match                map[string]ProcurementReadMatch
	Facts                map[string]ProcurementReadFacts
}

type ProcurementReadMatch struct {
	Present               bool
	Ready                 bool
	DraftTotal            string
	Version               string
	Scope                 string
	CatalogVATUnconfirmed bool
}

type ProcurementReadFacts struct {
	PaymentKind           string
	PaymentDays           *int
	PaymentTerms          *string
	ContractFormat        string
	HasTechSpec           *bool
	OfferValidityDays     *int
	RequiredDeliveryDays  *int
	DeliveryDaysConfirmed *int
}

// ProcurementSourceReadState describes freshness of one configured source.
type ProcurementSourceReadState struct {
	Source    string
	UpdatedAt time.Time
	Error     string
}
