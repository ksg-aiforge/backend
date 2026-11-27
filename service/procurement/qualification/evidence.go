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

const evidenceMaxBytes = 32000
const fragmentMaxBytes = 2400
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

	ambiguousLot  bool
	startsMidLine bool
	endsMidLine   bool
}

type EvidenceSet struct {
	Fragments []EvidenceFragment               `json:"fragments"`
	Complete  bool                             `json:"complete"`
	Issue     entities.QualificationReasonCode `json:"-"`
}

func BuildEvidence(input entities.QualificationInput, texts []DocumentText) EvidenceSet {
	builder := evidenceBuilder{result: EvidenceSet{Complete: input.CardVersion != ""}, budget: evidenceMaxBytes}
	builder.add(cardTitleSource, input.CardVersion, "", input.Card.Title)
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
			builder.add("card.lots.items", input.CardVersion, lot.ID, item.Name+"\n"+item.Description)
		}
	}
	for _, doc := range texts {
		if doc.File.Object == nil || doc.Limited || strings.TrimSpace(doc.Text) == "" {
			builder.incomplete(entities.QualificationIncompleteSource)
		}
		if doc.File.Object != nil {
			from := len(builder.result.Fragments)
			builder.add(doc.File.File.Name, doc.File.Object.SHA256, doc.File.File.LotID, doc.Text)
			for i := from; i < len(builder.result.Fragments); i++ {
				builder.result.Fragments[i].FileID = doc.File.File.ID
			}
		}
	}
	if len(texts) != len(input.Documents) {
		builder.incomplete(entities.QualificationIncompleteSource)
	}
	return builder.result
}

type evidenceBuilder struct {
	result EvidenceSet
	budget int
}

func (b *evidenceBuilder) add(source, version, lot, text string) {
	text = strings.TrimSpace(strings.ToValidUTF8(text, " "))
	ambiguousLot := lot == "" && namedLot.MatchString(text)
	if ambiguousLot {
		b.incomplete(entities.QualificationIncompleteSource)
	}
	startsMidLine := false
	for len(text) > 0 {
		size := min(len(text), b.budget, fragmentMaxBytes)
		for size < len(text) && size > 0 && !utf8.RuneStart(text[size]) {
			size--
		}
		if size == 0 {
			b.incomplete(entities.QualificationTruncatedEvidence)
			return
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
		b.budget -= size
		text = strings.TrimSpace(text[size:])
	}
}

func (b *evidenceBuilder) incomplete(reason entities.QualificationReasonCode) {
	b.result.Complete = false
	if b.result.Issue == "" || reason == entities.QualificationTruncatedEvidence {
		b.result.Issue = reason
	}
}

func evidenceProperty(label string) bool {
	return label == "description" || label == "deliveryterms" || strings.Contains(label, "заяв") ||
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
