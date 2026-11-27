package sberb2b

import (
	"encoding/json"
	"strings"
)

type requestRecord struct {
	ID           string        `json:"id"`
	Number       json.Number   `json:"number"`
	Name         string        `json:"name"`
	PublicStatus string        `json:"public_request_status"`
	Status       string        `json:"status"`
	Published    string        `json:"published_at"`
	Updated      string        `json:"updated_at"`
	Deadline     string        `json:"send_kp_until_at"`
	WithoutPrice *bool         `json:"without_start_price"`
	Condition    needCondition `json:"need_condition"`
	Categories   []struct {
		Name string `json:"name"`
	} `json:"categories"`
	Customer struct {
		Name string `json:"short_name"`
		INN  string `json:"inn"`
	} `json:"customer"`
}

type needCondition struct {
	Price            *json.Number `json:"total_price"`
	Comment          string       `json:"comment"`
	Deliveries       string       `json:"builded_string_from_deliveries"`
	Files            []needFile   `json:"attachments_files"`
	InteractionFiles []needFile   `json:"interaction_files"`
	Items            []needItem   `json:"condition_product_skus"`
}

type needFile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	OriginalName string `json:"original_name"`
	URL          string `json:"url"`
	WebPath      string `json:"web_path"`
}

type needItem struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Count       *json.Number `json:"count"`
	Description string       `json:"description"`
}

func (r requestRecord) categoryNames() string {
	var names []string
	for _, category := range r.Categories {
		if name := strings.TrimSpace(category.Name); name != "" {
			names = append(names, name)
		}
	}

	return strings.Join(names, "; ")
}
