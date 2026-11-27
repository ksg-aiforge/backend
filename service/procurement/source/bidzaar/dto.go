package bidzaar

import "encoding/json"

type listItem struct {
	ID        string `json:"id"`
	Number    string `json:"number"`
	Name      string `json:"name"`
	Status    int    `json:"status"`
	Published string `json:"publishDate"`
	Deadline  string `json:"acceptanceEndDate"`
}

type procedureData struct {
	ID      string `json:"id"`
	General struct {
		Number      string       `json:"number"`
		Name        string       `json:"name"`
		Description string       `json:"description"`
		Published   string       `json:"publishDate"`
		Modified    string       `json:"lastModified"`
		Status      int          `json:"status"`
		Archived    bool         `json:"isArchived"`
		Files       []publicFile `json:"files"`
	} `json:"generalInformation"`
	Parameters struct {
		Currency string `json:"currency"`
		Deadline string `json:"acceptanceEndDate"`
	} `json:"parameters"`
}

type publicFile struct {
	ID     string `json:"id"`
	FileID string `json:"fileId"`
	Name   string `json:"name"`
	URL    string `json:"url"`
}

type position struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Count       *json.Number `json:"count"`
	Unit        string       `json:"unit"`
	Files       []publicFile `json:"files"`
}

func (p position) isGoodsPosition() bool {
	return p.ID != "" && p.Name != "" && (p.Count != nil || p.Unit != "" || p.Files != nil)
}
