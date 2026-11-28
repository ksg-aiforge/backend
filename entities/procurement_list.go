package entities

import "time"

type TenderProductState string

const (
	TenderProductsFound         TenderProductState = "found"
	TenderProductsNotFound      TenderProductState = "not_found"
	TenderProductsReview        TenderProductState = "review"
	TenderProductsNotCalculated TenderProductState = "not_calculated"
)

type TenderListSort struct {
	Key       string `json:"key"`
	Direction string `json:"direction"`
}

type TenderListPageRequest struct {
	Text                       string         `json:"text"`
	Sources                    []string       `json:"sources"`
	Statuses                   []string       `json:"statuses"`
	Scores                     []string       `json:"scores"`
	Vendors                    []string       `json:"vendors"`
	DeadlineFrom               *time.Time     `json:"deadlineFrom"`
	DeadlineTo                 *time.Time     `json:"deadlineTo"`
	NMCMin                     *float64       `json:"nmcMin"`
	NMCMax                     *float64       `json:"nmcMax"`
	HideUnmatchedProducts      bool           `json:"hideUnmatchedProducts,omitempty"`
	IncludeUnconfirmedSoftware bool           `json:"includeUnconfirmedSoftware,omitempty"`
	IncludeArchived            bool           `json:"includeArchived"`
	Sort                       TenderListSort `json:"sort"`
	Page                       int            `json:"page"`
	PageSize                   int            `json:"pageSize"`
	PageToken                  string         `json:"pageToken"`
	Now                        time.Time      `json:"now"`
	QualificationVersion       string         `json:"qualificationVersion"`
	MatchingScope              string         `json:"matchingScope"`
}

type TenderListPage struct {
	Keys          []TenderListPageKey
	ProductStates map[ProcurementKey]TenderProductState
	WithoutNMC    map[TenderListPageKey]bool
	UpdatedAt     time.Time
	NextPageToken string
}

type TenderListPageKey struct {
	ProcurementKey

	Lot string
}
