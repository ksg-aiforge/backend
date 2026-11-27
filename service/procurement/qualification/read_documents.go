package qualification

import (
	"regexp"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

var techSpecName = regexp.MustCompile(`(^|[^[:alnum:]])тз([^[:alnum:]]|$)`)

// HasTechSpec projects the attachment state used by the API and fixture read surfaces.
func HasTechSpec(
	card entities.ProcurementCard,
	documents []entities.QualificationDocument,
	lot string,
) *bool {

	known := true
	considered := 0
	for _, document := range documents {
		if document.File.LotID != "" && document.File.LotID != lot {
			continue
		}
		considered++
		name := strings.ReplaceAll(strings.ToLower(document.File.Name), "ё", "е")
		if strings.Contains(name, "техническ") || strings.Contains(name, "техзадан") ||
			techSpecName.MatchString(name) {

			value := true
			return &value
		}
		if document.State != "ready" {
			known = false
		}
	}
	if !known || !card.AttachmentsComplete || (len(card.Files) > 0 && considered == 0) {
		return nil
	}
	value := false
	return &value
}
