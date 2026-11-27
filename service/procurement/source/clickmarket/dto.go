package clickmarket

import "encoding/json"

type searchRequest struct {
	Page    int               `json:"page"`
	PerPage int               `json:"perPage"`
	OrderBy map[string]string `json:"orderBy"`
}

type requestRecord struct {
	ID               string      `json:"id"`
	Number           json.Number `json:"number"`
	Name             string      `json:"name"`
	Status           string      `json:"status"`
	Published        string      `json:"publishedAt"`
	Updated          string      `json:"updatedAt"`
	Deadline         string      `json:"responseDate"`
	PurchaseType     string      `json:"purchaseType"`
	TotalPrice       *string     `json:"totalPriceWithNds"`
	ItemsCount       int         `json:"quoteRequestItemsCount"`
	AttachmentsCount int         `json:"attachmentsCount"`
	Customer         struct {
		Name string `json:"name"`
		INN  string `json:"inn"`
	} `json:"customer"`
	Requirements struct {
		SmallBusiness          *bool `json:"smallBusiness"`
		StartMaximumPriceKnown bool  `json:"startMaxPriceOfContract"`
	} `json:"requirements"`
	Delivery struct {
		Address string `json:"address"`
		Method  string `json:"method"`
		Terms   string `json:"terms"`
	} `json:"delivery"`
}

type item struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Quantity *string `json:"quantity"`
	Comment  string  `json:"commentCustomer"`
	Okei     struct {
		Name string `json:"name"`
	} `json:"okei"`
	OKPD2 struct {
		Code string `json:"code"`
	} `json:"okpd2"`
}

type attachment struct {
	ID   string `json:"id"`
	Name string `json:"originalName"`
	URL  string `json:"url"`
}
