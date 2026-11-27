package b2bcenter

type searchResponse struct {
	Trades *[]trade `json:"trades"`
}

type trade struct {
	ID          int64  `json:"trade_id"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Published   string `json:"date_published"`
	Deadline    string `json:"date_actual"`
	Organizer   string `json:"org_name_short"`
	Price       string `json:"price"`
}
