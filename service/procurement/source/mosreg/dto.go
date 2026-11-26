package mosreg

import "encoding/json"

type trade struct {
	ID            json.Number  `json:"Id"`
	Name          string       `json:"TradeName"`
	StateName     string       `json:"TradeStateName"`
	Published     string       `json:"PublicationDate"`
	Modified      string       `json:"LastModificationDate"`
	Deadline      string       `json:"FillingApplicationEndDate"`
	Customer      string       `json:"CustomerFullName"`
	Price         *json.Number `json:"InitialPrice"`
	Defined       bool         `json:"IsInitialPriceDefined"`
	SmallBusiness *bool        `json:"IsSmp"`
}

type document struct {
	ID        string `json:"Id"`
	Name      string `json:"FileName"`
	URL       string `json:"Url"`
	Published string `json:"UploadDate"`
}
