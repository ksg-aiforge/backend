package qualification

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const evidenceMaxBytes = 32000
const fragmentMaxBytes = 2400

type DocumentText struct {
	File    entities.QualificationDocument
	Text    string
	Limited bool
	Method  string
	Usage   ModelUsage
}

type EvidenceFragment struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Version string `json:"version,omitempty"`
	LotID   string `json:"lot_id,omitempty"`
	Text    string `json:"text"`
}

type EvidenceSet struct {
	Fragments []EvidenceFragment `json:"fragments"`
	Complete  bool               `json:"complete"`
}

func BuildEvidence(input entities.QualificationInput, texts []DocumentText) EvidenceSet {
	result := EvidenceSet{Complete: input.CardVersion != ""}
	budget := evidenceMaxBytes

	appendText := func(source, version, lot, text string) {
		text = strings.TrimSpace(strings.ToValidUTF8(text, " "))
		for len(text) > 0 {
			size := min(len(text), budget, fragmentMaxBytes)
			for size < len(text) && size > 0 && !utf8.RuneStart(text[size]) {
				size--
			}
			if size == 0 {
				result.Complete = false
				return
			}
			if size < len(text) {
				if boundary := strings.LastIndexAny(text[:size], "\n "); boundary > size/2 {
					size = boundary
				}
			}
			result.Fragments = append(result.Fragments, EvidenceFragment{
				ID: fmt.Sprintf("e%d", len(result.Fragments)+1), Source: source, Version: version,
				LotID: lot, Text: strings.TrimSpace(text[:size]),
			})
			budget -= size
			text = strings.TrimSpace(text[size:])
		}
	}

	appendText("card.title", input.CardVersion, "", input.Card.Title)
	appendText("card.kind", input.CardVersion, "", input.Card.Kind)
	names := make([]string, 0, len(input.Card.Properties))
	for key := range input.Card.Properties {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		label := normalized(key)
		if label != "description" && label != "deliveryterms" && !strings.Contains(label, "заяв") &&
			!strings.Contains(label, "процедур") && !strings.Contains(label, "цен") &&
			!strings.Contains(label, "нмц") && !strings.Contains(label, "мсп") &&
			!strings.Contains(label, "смп") && !strings.Contains(label, "способ") &&
			!strings.Contains(label, "условия участия") {
			continue
		}
		appendText("card."+key, input.CardVersion, "", key+": "+input.Card.Properties[key])
	}
	for _, lot := range input.Card.Lots {
		for _, item := range lot.Items {
			appendText("card.lots.items", input.CardVersion, lot.ID, item.Name+"\n"+item.Description)
		}
	}
	for _, doc := range texts {
		if doc.File.Object == nil || doc.Limited || strings.TrimSpace(doc.Text) == "" {
			result.Complete = false
		}
		if doc.File.Object != nil {
			appendText(doc.File.File.Name, doc.File.Object.SHA256, doc.File.File.LotID, doc.Text)
		}
	}
	if len(texts) != len(input.Documents) {
		result.Complete = false
	}
	return result
}

func readResponse(body io.Reader, limit int64) ([]byte, error) {
	value, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading service response")
	}
	if int64(len(value)) > limit {
		return nil, fmt.Errorf("service response exceeds %d bytes", limit)
	}
	return value, nil
}
