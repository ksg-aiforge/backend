package qualification

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const fragmentMaxBytes = 2400

const descriptionProperty = "description"
const cardTitleSource = "card.title"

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
	FileID  string `json:"-"`

	procedureSubject bool
	// descriptionOnly marks lot item fragments that carry no position name: a nameless item or the
	// continuation of a long one. Not serialised, so the common model sees the same JSON as before.
	descriptionOnly bool
	document        bool
	ambiguousLot    bool
	startsMidLine   bool
	endsMidLine     bool
}

type EvidenceSet struct {
	Fragments []EvidenceFragment `json:"fragments"`
	Complete  bool               `json:"complete"`

	incompleteDocumentLots []string
}

func BuildEvidence(input entities.QualificationInput, texts []DocumentText) EvidenceSet {
	builder := evidenceBuilder{
		result: EvidenceSet{Complete: input.CardVersion != "" && !input.Card.Partial && !input.CardUnavailable},
	}
	builder.addSubjectTitles(input.Card, input.CardVersion)
	builder.add("card.kind", input.CardVersion, "", input.Card.Kind)
	names := make([]string, 0, len(input.Card.Properties))
	for key := range input.Card.Properties {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		if !evidenceProperty(normalized(key)) {
			continue
		}
		builder.add("card."+key, input.CardVersion, "", key+": "+input.Card.Properties[key])
	}
	for _, lot := range input.Card.Lots {
		for _, item := range lot.Items {
			from := len(builder.result.Fragments)
			builder.add("card.lots.items", input.CardVersion, lot.ID, item.Name+"\n"+item.Description)
			for k := from; k < len(builder.result.Fragments); k++ {
				builder.result.Fragments[k].descriptionOnly = k > from || strings.TrimSpace(item.Name) == ""
			}
		}
	}
	builder.addDocuments(input.Documents, texts)
	return builder.result
}

type evidenceBuilder struct {
	result EvidenceSet
}

func (b *evidenceBuilder) addSubjectTitles(card entities.ProcurementCard, version string) {
	b.add(cardTitleSource, version, "", card.Title)
	if title, source := cardSubject(card); source == roseltorgProcedureSubjectSource {
		from := len(b.result.Fragments)
		b.add(source, version, card.Lots[0].ID, title)
		for i := from; i < len(b.result.Fragments); i++ {
			b.result.Fragments[i].procedureSubject = true
		}
	}
}

func (b *evidenceBuilder) addDocuments(documents []entities.QualificationDocument, texts []DocumentText) {
	for _, doc := range texts {
		if doc.File.Object == nil || doc.Limited || strings.TrimSpace(doc.Text) == "" {
			b.result.Complete = false
			b.result.incompleteDocumentLots = append(b.result.incompleteDocumentLots, doc.File.File.LotID)
		}
		if doc.File.Object != nil {
			from := len(b.result.Fragments)
			b.add(doc.File.File.Name, doc.File.Object.SHA256, doc.File.File.LotID, doc.Text)
			for i := from; i < len(b.result.Fragments); i++ {
				b.result.Fragments[i].FileID = doc.File.File.ID
				b.result.Fragments[i].document = true
			}
		}
	}
	if len(texts) != len(documents) {
		b.result.Complete = false
		for _, doc := range documents {
			b.result.incompleteDocumentLots = append(b.result.incompleteDocumentLots, doc.File.LotID)
		}
	}
}

func (b *evidenceBuilder) add(source, version, lot, text string) {
	text = strings.TrimSpace(strings.ToValidUTF8(text, " "))
	ambiguousLot := lot == "" && namedLot.MatchString(text)
	if ambiguousLot {
		b.result.Complete = false
	}
	startsMidLine := false
	for len(text) > 0 {
		size := min(len(text), fragmentMaxBytes)
		for size < len(text) && size > 0 && !utf8.RuneStart(text[size]) {
			size--
		}
		if size < len(text) {
			if boundary := strings.LastIndexAny(text[:size], "\n "); boundary > size/2 {
				size = boundary
			}
		}
		endsMidLine := size < len(text) &&
			!strings.HasPrefix(strings.TrimLeft(text[size:], " \t\r"), "\n")
		b.result.Fragments = append(b.result.Fragments, EvidenceFragment{
			ID: fmt.Sprintf("e%d", len(b.result.Fragments)+1), Source: source, Version: version,
			LotID: lot, Text: strings.TrimSpace(text[:size]),
			ambiguousLot: ambiguousLot, startsMidLine: startsMidLine, endsMidLine: endsMidLine,
		})
		startsMidLine = endsMidLine
		text = strings.TrimSpace(text[size:])
	}
}

func evidenceProperty(label string) bool {
	return label == descriptionProperty || label == "информация о процедуре" || label == "описание" ||
		label == "предмет закупки" || label == "deliveryterms" || strings.Contains(label, "заяв") ||
		strings.Contains(label, "процедур") || strings.Contains(label, "цен") ||
		strings.Contains(label, "нмц") || strings.Contains(label, "мсп") ||
		strings.Contains(label, "смп") || strings.Contains(label, "способ") ||
		strings.Contains(label, "условия участия")
}

func readResponse(body io.Reader, limit int64) ([]byte, error) {
	value, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, errors.New("reading service response")
	}
	if int64(len(value)) > limit {
		return nil, fmt.Errorf("service response exceeds %d bytes", limit)
	}
	return value, nil
}
