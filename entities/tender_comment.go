package entities

import "time"

type TenderComment struct {
	ID         string
	AuthorName string
	CreatedAt  time.Time
	Text       string
}
