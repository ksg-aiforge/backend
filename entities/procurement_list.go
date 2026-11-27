package entities

import "time"

type TenderListSort struct {
	Key       string `json:"key"`
	Direction string `json:"direction"`
}

type TenderListPageRequest struct {
	Text                 string         `json:"text"`
	Sources              []string       `json:"sources"`
	Statuses             []string       `json:"statuses"`
	Scores               []string       `json:"scores"`
	Vendors              []string       `json:"vendors"`
	DeadlineFrom         *time.Time     `json:"deadlineFrom"`
	DeadlineTo           *time.Time     `json:"deadlineTo"`
	NMCMin               *float64       `json:"nmcMin"`
	NMCMax               *float64       `json:"nmcMax"`
	IncludeArchived      bool           `json:"includeArchived"`
	Sort                 TenderListSort `json:"sort"`
	Page                 int            `json:"page"`
	PageSize             int            `json:"pageSize"`
	PageToken            string         `json:"pageToken"`
	Now                  time.Time      `json:"now"`
	QualificationVersion string         `json:"qualificationVersion"`
	MatchingScope        string         `json:"matchingScope"`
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
