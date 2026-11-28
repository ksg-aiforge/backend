package sberb2b

import (
	"encoding/json"
	"strings"
)

type requestRecord struct {
	ID           string          `json:"id"`
	Number       json.Number     `json:"number"`
	Name         string          `json:"name"`
	PublicStatus string          `json:"public_request_status"`
	Status       string          `json:"status"`
	Published    string          `json:"published_at"`
	Updated      string          `json:"updated_at"`
	Deadline     string          `json:"send_kp_until_at"`
	WithoutPrice *bool           `json:"without_start_price"`
	Condition    needCondition   `json:"need_condition"`
	Categories   json.RawMessage `json:"categories"`
	Customer     struct {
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

// escapeCategory keeps the "; " separator of the joined names unambiguous: a backslash and a semicolon
// inside a name are escaped with a backslash.
func escapeCategory(name string) string {
	return strings.NewReplacer(`\`, `\\`, ";", `\;`).Replace(name)
}

// categoryNames joins the unique category names. The field is only a hint, so any unexpected shape
// (not a list, items that are neither objects with a name nor strings) is skipped instead of failing the card.
func (r requestRecord) categoryNames() string {
	var items []json.RawMessage
	if json.Unmarshal(r.Categories, &items) != nil {
		return ""
	}
	var names []string
	seen := make(map[string]bool)
	for _, item := range items {
		var object struct {
			Name string `json:"name"`
		}
		name := ""
		if json.Unmarshal(item, &object) == nil {
			name = object.Name
		} else if json.Unmarshal(item, &name) != nil {
			continue
		}
		if name = strings.TrimSpace(name); name != "" && !seen[name] {
			seen[name] = true
			names = append(names, escapeCategory(name))
		}
	}

	return strings.Join(names, "; ")
}
