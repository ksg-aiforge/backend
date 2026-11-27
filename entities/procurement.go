package entities

import (
	"strings"
	"time"
)

type ProcurementKey struct {
	Source     string `json:"source"`
	ExternalID string `json:"externalId"`
}

type ProcurementStatus string

const (
	ProcurementStatusUnknown      ProcurementStatus = "unknown"
	ProcurementStatusAwaitingOpen ProcurementStatus = "awaiting_open"
	ProcurementStatusOpen         ProcurementStatus = "open"
	ProcurementStatusClosed       ProcurementStatus = "closed"
	ProcurementStatusUnconfirmed  ProcurementStatus = "unconfirmed"
)

type ProcurementParty struct {
	Name string `json:"name"`
	INN  string `json:"inn,omitempty"`
}

type ProcurementItem struct {
	ID          string  `json:"id,omitempty"`
	Name        string  `json:"name"`
	Quantity    *string `json:"quantity,omitempty"`
	Unit        string  `json:"unit,omitempty"`
	OKPD2       string  `json:"okpd2,omitempty"`
	Description string  `json:"description,omitempty"`
}

type ProcurementFile struct {
	ID          string     `json:"id"`
	LotID       string     `json:"lotId,omitempty"`
	Name        string     `json:"name"`
	URL         string     `json:"url"`
	PublishedAt *time.Time `json:"publishedAt,omitempty"`
}

type ProcurementLot struct {
	ID             string             `json:"id"`
	Number         string             `json:"number,omitempty"`
	Subject        string             `json:"subject"`
	Price          *string            `json:"price,omitempty"`
	OriginalStatus string             `json:"originalStatus,omitempty"`
	Customers      []ProcurementParty `json:"customers,omitempty"`
	DeliveryPlaces []string           `json:"deliveryPlaces,omitempty"`
	Items          []ProcurementItem  `json:"items,omitempty"`
}

type ProcurementSummary struct {
	Key                 ProcurementKey    `json:"key"`
	Number              string            `json:"number"`
	URL                 string            `json:"url,omitempty"`
	Channel             string            `json:"channel,omitempty"`
	CardURL             string            `json:"cardUrl,omitempty"`
	Title               string            `json:"title,omitempty"`
	Status              ProcurementStatus `json:"status"`
	OriginalStatus      string            `json:"originalStatus,omitempty"`
	PublishedAt         *time.Time        `json:"publishedAt,omitempty"`
	UpdatedAt           *time.Time        `json:"updatedAt,omitempty"`
	InitialPrice        *string           `json:"initialPrice,omitempty"`
	SmallBusinessesOnly *bool             `json:"smallBusinessesOnly,omitempty"`
	CustomerName        string            `json:"customerName,omitempty"`
	Deadline            *time.Time        `json:"deadline,omitempty"`
}

func (s ProcurementSummary) StatusForImport(at time.Time) ProcurementStatus {
	if s.Status == ProcurementStatusUnknown && s.Deadline != nil && s.Deadline.After(at) {
		return ProcurementStatusAwaitingOpen
	}
	return s.Status
}

func (s ProcurementSummary) SubmissionClosed(at time.Time) bool {
	if s.Status == ProcurementStatusClosed || (s.Deadline != nil && !s.Deadline.After(at)) {
		return true
	}
	switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s.OriginalStatus)), "ё", "е") {
	case "рассмотрение заявок", "заключение договоров", "заключение договора", "заключение контракта",
		"завершен", "завершена", "завершено", "процедура завершена":
		return true
	default:
		return false
	}
}

type ProcurementCard struct {
	ProcurementSummary

	Kind                string              `json:"kind,omitempty"`
	Organizer           ProcurementParty    `json:"organizer"`
	Price               *string             `json:"price,omitempty"`
	Currency            string              `json:"currency,omitempty"`
	SmallFirms          *bool               `json:"smallFirms,omitempty"`
	Lots                []ProcurementLot    `json:"lots,omitempty"`
	Files               []ProcurementFile   `json:"files,omitempty"`
	Properties          map[string]string   `json:"properties,omitempty"`
	Raw                 []ProcurementObject `json:"-"`
	RefreshAt           *time.Time          `json:"-"`
	Partial             bool                `json:"partial,omitempty"`
	AttachmentsComplete bool                `json:"-"`
}

type ProcurementPollMode string

const (
	ProcurementPollBootstrap   ProcurementPollMode = "bootstrap"
	ProcurementPollIncremental ProcurementPollMode = "incremental"
	ProcurementPollReconcile   ProcurementPollMode = "reconcile"
)
