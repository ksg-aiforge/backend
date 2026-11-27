package entities

import "time"

type TenderListSort struct {
	Key       string
	Direction string
}

type TenderListPageRequest struct {
	Text                 string
	Sources              []string
	Statuses             []string
	Scores               []string
	Vendors              []string
	DeadlineFrom         *time.Time
	DeadlineTo           *time.Time
	NMCMin               *float64
	NMCMax               *float64
	IncludeArchived      bool
	Sort                 TenderListSort
	Page                 int
	PageSize             int
	PageToken            string
	Now                  time.Time
	QualificationVersion string
	MatchingScope        string
}

type TenderListPage struct {
	Keys          []TenderListPageKey
	Total         int
	UpdatedAt     time.Time
	NextPageToken string
}

type TenderListPageKey struct {
	ProcurementKey
	Lot string
}
