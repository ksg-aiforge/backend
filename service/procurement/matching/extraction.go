package matching

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type Source struct {
	ID       string `json:"id"`
	Anchor   string `json:"anchor"`
	Version  string `json:"version"`
	Lot      string `json:"lot_id"`
	Address  string `json:"address"`
	Role     string `json:"role"`
	Text     string `json:"text"`
	Required bool   `json:"-"`
}
type Evidence struct {
	ID    string `json:"id"`
	Quote string `json:"quote"`
}
type Fact struct {
	Target    string     `json:"target"`
	Field     string     `json:"field"`
	Value     string     `json:"value"`
	Qualifier string     `json:"qualifier"`
	Action    string     `json:"action"`
	Evidence  []Evidence `json:"evidence"`
}
type Line struct {
	Ref       string   `json:"row_ref"`
	Anchor    string   `json:"anchor"`
	Number    string   `json:"number"`
	Raw       string   `json:"raw"`
	Sources   []string `json:"source_ids"`
	Facts     []Fact   `json:"facts,omitempty"`
	History   []Fact   `json:"history,omitempty"`
	Questions []string `json:"questions,omitempty"`
	Lot       string   `json:"lot_id,omitempty"`
}

func (l Line) Value(key string) string {
	for _, f := range l.Facts {
		if f.Field == key {
			return f.Value
		}
	}
	return ""
}
func (l Line) Allowed(key string) bool {
	for _, f := range l.Facts {
		if f.Field == key && f.Qualifier == "allowed" && len(f.Evidence) > 0 {
			return true
		}
	}
	return false
}

type Issue struct {
	Source string `json:"source_id"`
	Reason string `json:"reason"`
}
type Extraction struct {
	Rows       []Line  `json:"rows"`
	Facts      []Fact  `json:"facts"`
	Unresolved []Issue `json:"unresolved"`
}
type RequirementSet struct {
	Lines    []Line   `json:"rows"`
	LotFacts []Fact   `json:"lot_facts,omitempty"`
	Sources  []Source `json:"sources"`
	Complete bool     `json:"complete"`
	Issues   []Issue  `json:"issues,omitempty"`
}
type documentReader interface {
	Extract(context.Context, entities.QualificationDocument) (qualification.DocumentText, error)
}
type Model interface {
	Run(context.Context, entities.MatchClaim, string, any, func([]byte) error) error
}

func compact(text string) string { return strings.Join(strings.Fields(text), " ") }
func literal(source, quote string) bool {
	return strings.TrimSpace(quote) != "" && strings.Contains(compact(source), compact(quote))
}
func validateExtraction(src []Source, out Extraction) error {
	index := map[string]Source{}
	for _, s := range src {
		index[s.ID] = s
	}
	ordinal := map[string]int{}
	refs := map[string]bool{}
	for _, line := range out.Rows {
		if len(line.Sources) == 0 || strings.TrimSpace(line.Raw) == "" {
			return errors.New("row without evidence")
		}
		first := index[line.Sources[0]]
		ordinal[first.ID]++
		if first.ID == "" || first.Role != "data" || line.Anchor != first.Anchor || line.Ref != fmt.Sprintf("%s#%d", first.ID, ordinal[first.ID]) {
			return errors.New("invalid extracted row identity")
		}
		texts := []string{}
		for _, id := range line.Sources {
			s, ok := index[id]
			if !ok {
				return errors.New("unknown source")
			}
			texts = append(texts, s.Text)
		}
		if !literal(strings.Join(texts, " "), line.Raw) {
			return errors.New("source row not found")
		}
		refs[line.Ref] = true
	}
	for _, f := range out.Facts {
		if !refs[f.Target] && f.Target != "lot" && !(strings.HasPrefix(f.Target, "number:") && len(f.Target) > 7) {
			return errors.New("invalid fact target")
		}
		if len(f.Evidence) == 0 || f.Value == "" {
			return errors.New("fact without evidence")
		}
		for _, e := range f.Evidence {
			s, ok := index[e.ID]
			if !ok || !literal(s.Text, e.Quote) {
				return errors.New("unknown fact citation")
			}
		}
	}
	for _, i := range out.Unresolved {
		if _, ok := index[i.Source]; !ok || strings.TrimSpace(i.Reason) == "" {
			return errors.New("invalid unresolved source")
		}
	}
	return nil
}

type extractInput struct {
	Lot     string   `json:"lot_id"`
	Chunk   string   `json:"chunk_id"`
	Sources []Source `json:"sources"`
}

func ExtractLines(ctx context.Context, claim entities.MatchClaim, in entities.QualificationInput, reader documentReader, model Model) (RequirementSet, error) {
	result := RequirementSet{Complete: true}
	var facts []Fact
	refs := map[string]string{}
	for _, batch := range cardSources(in, claim.Lot) {
		if err := extractBatch(ctx, claim, batch, model, &result, &facts, refs); err != nil {
			return result, err
		}
	}
	for i, doc := range in.Documents {
		id := fmt.Sprintf("d%d", i+1)
		if doc.State != "ready" || doc.Object == nil {
			result.incomplete(id, "Вложение недоступно")
			continue
		}
		text, err := reader.Extract(ctx, doc)
		if err != nil || text.Limited {
			result.incomplete(id, "Вложение прочитано не полностью")
			continue
		}
		batches := documentSources(id, doc, text.Text)
		for _, batch := range batches {
			if err := extractBatch(ctx, claim, batch, model, &result, &facts, refs); err != nil {
				return result, err
			}
		}
	}
	mergeRows(&result, refs)
	applyFacts(&result, facts, refs)
	if len(result.Lines) == 0 {
		result.incomplete("card", "Состав закупки не установлен")
	}
	return result, nil
}
func (s *RequirementSet) incomplete(id, reason string) {
	s.Complete = false
	s.Issues = append(s.Issues, Issue{id, reason})
}
func extractBatch(ctx context.Context, claim entities.MatchClaim, batch []Source, model Model, set *RequirementSet, facts *[]Fact, refs map[string]string) error {
	if len(batch) == 0 {
		return nil
	}
	var out Extraction
	err := model.Run(ctx, claim, ExtractStage, extractInput{claim.Lot, batch[0].ID, batch}, func(b []byte) error {
		if err := json.Unmarshal(b, &out); err != nil {
			return err
		}
		return validateExtraction(batch, out)
	})
	if err != nil {
		return err
	}
	sources := map[string]Source{}
	for _, s := range batch {
		sources[s.ID] = s
		meta := s
		meta.Text = ""
		set.Sources = append(set.Sources, meta)
	}
	covered := map[string]bool{}
	for _, l := range out.Rows {
		l.Lot = sources[l.Sources[0]].Lot
		set.Lines = append(set.Lines, l)
		refs[l.Ref] = l.Ref
		for _, id := range l.Sources {
			covered[id] = true
		}
	}
	for _, s := range batch {
		if s.Required && !covered[s.ID] {
			set.incomplete(s.ID, "Строка источника пропущена при извлечении")
		}
	}
	*facts = append(*facts, out.Facts...)
	for _, i := range out.Unresolved {
		set.incomplete(i.Source, i.Reason)
	}
	return nil
}
func cardSources(in entities.QualificationInput, scope string) [][]Source {
	var groups [][]Source
	for i, lot := range in.Card.Lots {
		for j, item := range lot.Items {
			id := fmt.Sprintf("c%d-%d", i+1, j+1)
			parts := []string{item.Name, item.Description}
			if item.Quantity != nil {
				parts = append(parts, *item.Quantity, item.Unit)
			}
			s := Source{ID: id, Anchor: id, Version: in.CardVersion, Lot: lot.ID, Address: "card/item/" + item.ID, Role: "data", Text: strings.TrimSpace(strings.Join(parts, " ")), Required: true}
			groups = append(groups, []Source{s})
		}
	}
	var properties []string
	for k, v := range in.Card.Properties {
		properties = append(properties, k+": "+v)
	}
	sort.Strings(properties)
	if len(properties) > 0 {
		groups = append(groups, []Source{{ID: "conditions", Anchor: "conditions", Version: in.CardVersion, Lot: scope, Address: "card/properties", Role: "context", Text: strings.Join(properties, "\n")}})
	}
	return groups
}

// Numbered lines can co-refer across documents only within the same lot. Repeated
// numbers in one source are ambiguous and must not discard purchased quantities.
func mergeRows(set *RequirementSet, refs map[string]string) {
	groups := map[string][]int{}
	for i, l := range set.Lines {
		if l.Number != "" {
			groups[l.Lot+"\x00"+l.Number] = append(groups[l.Lot+"\x00"+l.Number], i)
		}
	}
	drop := map[int]bool{}
	for _, ix := range groups {
		if len(ix) < 2 {
			continue
		}
		seen := map[string]bool{}
		ambiguous := false
		for _, i := range ix {
			id := set.Lines[i].Sources[0]
			owner := strings.SplitN(id, "-", 2)[0]
			if seen[owner] {
				ambiguous = true
			}
			seen[owner] = true
		}
		if ambiguous {
			for _, i := range ix {
				set.Lines[i].Questions = append(set.Lines[i].Questions, "Неоднозначный номер строки")
			}
			continue
		}
		first := &set.Lines[ix[0]]
		for _, i := range ix[1:] {
			other := set.Lines[i]
			refs[other.Ref] = first.Ref
			first.Sources = append(first.Sources, other.Sources...)
			first.Raw += "\n" + other.Raw
			drop[i] = true
		}
	}
	kept := []Line{}
	for i, l := range set.Lines {
		if !drop[i] {
			kept = append(kept, l)
		}
	}
	set.Lines = kept
}
func applyFacts(set *RequirementSet, facts []Fact, refs map[string]string) {
	ordered := slices.Clone(facts)
	slices.SortStableFunc(ordered, func(a, b Fact) int {
		if a.Action == "amended" && b.Action != "amended" {
			return 1
		}
		if b.Action == "amended" && a.Action != "amended" {
			return -1
		}
		return 0
	})
	byNumber := map[string][]int{}
	byRef := map[string]int{}
	for i, l := range set.Lines {
		byRef[l.Ref] = i
		if l.Number != "" {
			byNumber[l.Number] = append(byNumber[l.Number], i)
		}
	}
	for _, f := range ordered {
		if f.Target == "lot" {
			set.LotFacts = append(set.LotFacts, f)
			continue
		}
		var ix []int
		if num, ok := strings.CutPrefix(f.Target, "number:"); ok {
			ix = byNumber[num]
		} else {
			ref := f.Target
			if v := refs[ref]; v != "" {
				ref = v
			}
			if i, ok := byRef[ref]; ok {
				ix = []int{i}
			}
		}
		if len(ix) != 1 {
			if len(ix) == 0 {
				set.incomplete(f.Target, "Не определена строка требования")
			} else {
				for _, i := range ix {
					set.Lines[i].Questions = append(set.Lines[i].Questions, "Неоднозначная ссылка на строку")
				}
			}
			continue
		}
		applyFact(&set.Lines[ix[0]], f)
	}
	for i := range set.Lines {
		for _, f := range set.LotFacts {
			applyFact(&set.Lines[i], f)
		}
	}
}
func applyFact(l *Line, f Fact) {
	if f.Action == "conflict" {
		l.Questions = append(l.Questions, "Противоречие: "+f.Field)
	}
	if f.Field != "other" {
		for i, old := range l.Facts {
			if old.Field != f.Field || (old.Qualifier == "at_least" && f.Qualifier == "at_most") || (old.Qualifier == "at_most" && f.Qualifier == "at_least") {
				continue
			}
			if f.Action == "amended" && old.Action != "amended" {
				l.History = append(l.History, old)
				l.Facts[i] = f
				return
			}
			if compact(old.Value) != compact(f.Value) || old.Qualifier != f.Qualifier {
				l.Questions = append(l.Questions, "Противоречие: "+f.Field)
			} else {
				l.Facts[i].Evidence = append(old.Evidence, f.Evidence...)
				return
			}
		}
	}
	l.Facts = append(l.Facts, f)
}
func documentSources(id string, doc entities.QualificationDocument, body string) [][]Source {
	// Keep table rows intact and carry the last header across chunk boundaries.
	const budget = 10000
	var result [][]Source
	var batch []Source
	size := 0
	var header *Source
	lines := strings.Split(body, "\n")
	for i, raw := range lines {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		row := id + "-" + strconv.Itoa(i+1)
		src := Source{ID: row, Anchor: row, Version: doc.Object.SHA256, Lot: doc.File.LotID, Address: doc.File.Name + "#L" + strconv.Itoa(i+1), Role: "data", Text: raw}
		table := strings.HasPrefix(strings.TrimSpace(raw), "|")
		delimiter := func(v string) bool { return strings.Contains(v, "---") && strings.Trim(v, " \t:|-\r") == "" }
		if table && delimiter(raw) {
			continue
		}
		if table && i+1 < len(lines) && delimiter(lines[i+1]) {
			src.Role = "context"
			h := src
			header = &h
		} else if table {
			src.Required = true
		} else {
			header = nil
		}
		if size+len(raw) > budget && len(batch) > 0 {
			result = append(result, batch)
			batch = nil
			size = 0
			if header != nil && src.Role != "context" {
				batch = append(batch, *header)
				size = len(header.Text)
			}
		}
		batch = append(batch, src)
		size += len(raw)
	}
	if len(batch) > 0 {
		result = append(result, batch)
	}
	return result
}
