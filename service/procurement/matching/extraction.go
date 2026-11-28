package matching

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/qualification"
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
	// Name is the name of the card position; it is never sent to the model.
	Name string `json:"-"`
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
		if f.Field == key && f.Qualifier == permissionAllowed && len(f.Evidence) > 0 {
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
	NonProduct []string `json:"non_product_sources"`
	Rows       []Line   `json:"rows"`
	Facts      []Fact   `json:"facts"`
	Unresolved []Issue  `json:"unresolved"`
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
func verifyRow(line Line, index map[string]Source, ordinal map[string]int) error {
	if len(line.Sources) == 0 || strings.TrimSpace(line.Raw) == "" {
		return errors.New("row without evidence")
	}
	first := index[line.Sources[0]]
	ordinal[first.ID]++
	if first.ID == "" || first.Role != dataRole || line.Anchor != first.Anchor ||
		line.Ref != fmt.Sprintf("%s#%d", first.ID, ordinal[first.ID]) {

		return errors.New("invalid extracted row identity")
	}
	var text []string
	for _, id := range line.Sources {
		s, exists := index[id]
		if !exists {
			return errors.New("unknown source")
		}
		text = append(text, s.Text)
	}
	if !literal(strings.Join(text, " "), line.Raw) {
		return errors.New("source row not found")
	}
	return nil
}
func verifyFact(f Fact, rows map[string]Line, index map[string]Source) error {
	line, linked := rows[f.Target]
	num, named := strings.CutPrefix(f.Target, "number:")
	if !linked && f.Target != "lot" && (!named || num == "") {
		return errors.New("invalid fact target")
	}
	if len(f.Evidence) == 0 || strings.TrimSpace(f.Value) == "" {
		return errors.New("fact without evidence")
	}
	var quotes []string
	for _, e := range f.Evidence {
		s, ok := index[e.ID]
		if !ok || !literal(s.Text, e.Quote) {
			return errors.New("unknown fact citation")
		}
		if linked && !slices.Contains(line.Sources, e.ID) && s.Role != contextRole {
			return errors.New("fact cites another row")
		}
		quotes = append(quotes, e.Quote)
	}
	text := strings.ToLower(compact(strings.Join(quotes, " ")))
	if !strings.Contains(text, strings.ToLower(compact(f.Value))) {
		return errors.New("value missing from cited text")
	}
	if err := checkPermission(f, text); err != nil {
		return err
	}
	if named && !strings.Contains(text, num) {
		return errors.New("amendment missing target number")
	}
	return nil
}
func checkPermission(f Fact, text string) error {
	if (f.Field == "partial_bid" || f.Field == equivalentField || f.Field == stackingField || f.Field == bundleField) &&
		f.Qualifier == permissionAllowed {

		for _, denied := range []string{"не допуска", "запрещ", "не разреш", "не предусмотр"} {
			if strings.Contains(text, denied) {
				return errors.New("contradictory permission")
			}
		}
	}
	return nil
}
func validateExtraction(src []Source, out Extraction) error {
	index := map[string]Source{}
	for _, s := range src {
		index[s.ID] = s
	}
	rows := map[string]Line{}
	ordinal := map[string]int{}
	for _, l := range out.Rows {
		if err := verifyRow(l, index, ordinal); err != nil {
			return err
		}
		rows[l.Ref] = l
	}
	for _, f := range out.Facts {
		if err := verifyFact(f, rows, index); err != nil {
			return err
		}
	}
	for _, id := range out.NonProduct {
		if _, ok := index[id]; !ok {
			return errors.New("unrecognized non-product source")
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

func ExtractLines(
	ctx context.Context,
	claim entities.MatchClaim,
	in entities.QualificationInput,
	reader documentReader,
	model Model,
) (RequirementSet, error) {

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
		if err != nil && claim.Attempts < 3 {
			return result, &StageError{"document_conversion_failed", true}
		}
		if err != nil || text.Limited {
			result.incomplete(id, "Вложение прочитано не полностью")
			continue
		}
		if !bindDocumentToLot(&doc, claim.Lot, in.Card.Lots, &text.Text) {
			result.incomplete(id, "Не установлена принадлежность документа к лоту")
			continue
		}
		batches := documentSources(id, doc, text.Text)
		for _, batch := range batches {
			if extractErr := extractBatch(ctx, claim, batch, model, &result, &facts, refs); extractErr != nil {
				return result, extractErr
			}
		}
	}
	mergeRows(&result, refs)
	applyFacts(&result, facts, refs)
	seedCardQuantities(&result, in)
	flagHiddenTerms(&result)
	result.checkLineCount()
	return result, nil
}

func (s *RequirementSet) checkLineCount() {
	if len(s.Lines) == 0 {
		s.incomplete("card", "Состав закупки не установлен")
	}
}
func bindDocumentToLot(
	doc *entities.QualificationDocument,
	scope string,
	lots []entities.ProcurementLot,
	text *string,
) bool {

	if doc.SharedAcrossLots {
		if len(lots) != 1 {
			return false
		}
		scoped, ok := scopeLotText(*text, lots[0].Number)
		if !ok {
			return false
		}
		*text = scoped
	}
	if doc.File.LotID == "" {
		doc.File.LotID = scope
	}
	return true
}
func (s *RequirementSet) incomplete(id, reason string) {
	s.Complete = false
	s.Issues = append(s.Issues, Issue{id, reason})
}

// askModel asks again while the answer is unusable or cut off.
func askModel(ctx context.Context, claim entities.MatchClaim, batch []Source, model Model) (Extraction, error) {
	var out Extraction
	var err error
	for range extractAttempts {
		err = model.Run(ctx, claim, ExtractStage, extractInput{claim.Lot, batch[0].ID, batch}, func(b []byte) error {
			out = Extraction{}
			if e := json.Unmarshal(b, &out); e != nil {
				return e
			}
			return acceptExtraction(batch, &out)
		})
		var stage *StageError
		if !errors.As(err, &stage) || !retryableAnswer(stage.Code) {
			break
		}
	}
	return out, err
}

// recordBatch puts the rows of an accepted answer into the set and notes every uncovered source.
func recordBatch(set *RequirementSet, refs map[string]string, batch []Source, out Extraction) {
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
	markOtherSources(out, sources, covered)
	for _, s := range batch {
		if s.Role == dataRole && !covered[s.ID] {
			set.incomplete(s.ID, "Строка источника пропущена при извлечении")
		}
		if s.Address == "card/properties" && !covered[s.ID] {
			set.incomplete(s.ID, "Условия закупки из карточки не разобраны")
		}
	}
}

func extractBatch(
	ctx context.Context,
	claim entities.MatchClaim,
	batch []Source,
	model Model,
	set *RequirementSet,
	facts *[]Fact,
	refs map[string]string,
) error {

	if len(batch) == 0 {
		return nil
	}
	out, err := askModel(ctx, claim, batch, model)
	if err != nil {
		return err
	}
	recordBatch(set, refs, batch, out)
	*facts = append(*facts, out.Facts...)
	for _, i := range out.Unresolved {
		set.incomplete(i.Source, i.Reason)
	}
	return nil
}
func markOtherSources(out Extraction, sources map[string]Source, covered map[string]bool) {
	for _, f := range out.Facts {
		for _, e := range f.Evidence {
			if !sources[e.ID].Required {
				covered[e.ID] = true
			}
		}
	}
	for _, id := range out.NonProduct {
		if !sources[id].Required {
			covered[id] = true
		}
	}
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
			s := Source{
				ID:       id,
				Anchor:   id,
				Version:  in.CardVersion,
				Lot:      lot.ID,
				Address:  "card/item/" + item.ID,
				Role:     dataRole,
				Text:     strings.TrimSpace(strings.Join(parts, " ")),
				Required: true,
				Name:     item.Name,
			}
			groups = append(groups, []Source{s})
		}
	}
	var properties []string
	for k, v := range in.Card.Properties {
		properties = append(properties, k+": "+v)
	}
	sort.Strings(properties)
	if len(properties) > 0 {
		groups = append(
			groups,
			[]Source{
				{
					ID:      "conditions",
					Anchor:  "conditions",
					Version: in.CardVersion,
					Lot:     scope,
					Address: "card/properties",
					Role:    contextRole,
					Text:    strings.Join(properties, "\n"),
				},
			},
		)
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
		if ambiguousNumber(set, ix) {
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
func ambiguousNumber(set *RequirementSet, ix []int) bool {
	seen := map[string]bool{}
	for _, i := range ix {
		owner := strings.SplitN(set.Lines[i].Sources[0], "-", 2)[0]
		if seen[owner] {
			return true
		}
		seen[owner] = true
	}
	return false
}
func factTargets(target string, refs map[string]string, byNumber map[string][]int, byRef map[string]int) []int {
	if n, ok := strings.CutPrefix(target, "number:"); ok {
		return byNumber[n]
	}
	if r := refs[target]; r != "" {
		target = r
	}
	if i, exists := byRef[target]; exists {
		return []int{i}
	}
	return nil
}
func applyFacts(set *RequirementSet, facts []Fact, refs map[string]string) {
	ordered := slices.Clone(facts)
	slices.SortStableFunc(ordered, func(a, b Fact) int {
		if a.Action == amendedFact && b.Action != amendedFact {
			return 1
		}
		if b.Action == amendedFact && a.Action != amendedFact {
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
		ix := factTargets(f.Target, refs, byNumber, byRef)
		applyToTargets(set, f, ix)
	}
	for i := range set.Lines {
		for _, f := range set.LotFacts {
			applyFact(&set.Lines[i], f)
		}
	}
}
func applyToTargets(set *RequirementSet, f Fact, ix []int) {
	if len(ix) != 1 {
		if len(ix) == 0 {
			set.incomplete(f.Target, "Не определена строка требования")
		} else {
			for _, i := range ix {
				set.Lines[i].Questions = append(set.Lines[i].Questions, "Неоднозначная ссылка на строку")
			}
		}
		return
	}
	applyFact(&set.Lines[ix[0]], f)
}
func applyFact(l *Line, f Fact) {
	if f.Action == "conflict" {
		l.Questions = append(l.Questions, "Противоречие: "+f.Field)
	}
	if f.Field != otherField && f.Field != customerTermField {
		for i, old := range l.Facts {
			if old.Field != f.Field || (old.Qualifier == minimumValue && f.Qualifier == maximumValue) ||
				(old.Qualifier == maximumValue && f.Qualifier == minimumValue) {

				continue
			}
			if f.Action == amendedFact && old.Action != amendedFact {
				l.History = append(l.History, old)
				l.Facts[i] = f
				return
			}
			if compact(old.Value) != compact(f.Value) || old.Qualifier != f.Qualifier {
				l.Questions = append(l.Questions, "Противоречие: "+f.Field)
			} else {
				l.Facts[i].Evidence = append(l.Facts[i].Evidence, f.Evidence...)
				return
			}
		}
	}
	l.Facts = append(l.Facts, f)
}

var lotNumber = regexp.MustCompile(`(?i)лот(?:а|у|ом|е)?\s*№?\s*([0-9]+)`)
var numberedRow = regexp.MustCompile(`^\s*[0-9]+[.)]\s+\S`)

var lotHeading = regexp.MustCompile(`(?i)^\s*[#*|]*\s*лот\s*(?:№|N)?\s*([0-9]+)(?:[.:|*\s]|$)`)

func scopeLotText(text, number string) (string, bool) {
	if number == "" {
		return "", false
	}
	lines := strings.Split(text, "\n")
	selected := false
	found := false
	for i, line := range lines {
		refs := lotNumber.FindAllStringSubmatch(line, -1)
		head := lotHeading.FindStringSubmatch(line)
		if len(head) > 1 {
			if len(refs) != 1 {
				return "", false
			}
			selected = head[1] == number
			found = found || selected
		} else if selected && slices.ContainsFunc(refs, func(ref []string) bool { return ref[1] != number }) {
			return "", false
		}
		if !selected {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n"), found
}
func productTableHeader(s string) bool {
	s = strings.ToLower(s)
	for _, token := range []string{"товар", "наименование", "артикул", skuField, "продукт", productField} {
		if strings.Contains(s, token) {
			return true
		}
	}
	return false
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
		src := Source{
			ID:      row,
			Anchor:  row,
			Version: doc.Object.SHA256,
			Lot:     doc.File.LotID,
			Address: doc.File.Name + "#L" + strconv.Itoa(i+1),
			Role:    dataRole,
			Text:    raw,
		}
		src.Required = numberedRow.MatchString(raw) && strings.Contains(strings.ToLower(raw), "лицензи")
		table := strings.HasPrefix(strings.TrimSpace(raw), "|")
		delimiter := func(v string) bool { return strings.Contains(v, "---") && strings.Trim(v, " \t:|-\r") == "" }
		if table && delimiter(raw) {
			continue
		}
		switch {
		case table && i+1 < len(lines) && delimiter(lines[i+1]):
			src.Role = contextRole
			h := src
			header = &h
		case table:
			src.Required = header != nil && productTableHeader(header.Text)
		default:
			header = nil
		}
		if size+len(raw) > budget && len(batch) > 0 {
			result = append(result, batch)
			batch = nil
			size = 0
			if header != nil && src.Role != contextRole {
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

// extractAttempts bounds repeated asks for one batch whose answer is unusable
// (the call journal caps the same request at three tries as well).
const extractAttempts = 3

// acceptExtraction validates rows strictly, but a single unprovable fact no longer
// discards the whole answer: the fact is removed and the loss stays visible on its
// row (Questions) or as an unresolved source. A product row that kept no
// product, SKU or other requirement fact is an unusable answer and is retried.
func acceptExtraction(src []Source, out *Extraction) error {
	index := map[string]Source{}
	for _, s := range src {
		index[s.ID] = s
	}
	rows := map[string]Line{}
	ordinal := map[string]int{}
	for _, l := range out.Rows {
		if err := verifyRow(l, index, ordinal); err != nil {
			return err
		}
		rows[l.Ref] = l
	}
	normalizeTargets(out, rows)
	if uncovered(src, *out) {
		return errors.New("required source not covered")
	}
	pruneFacts(src[0].ID, out, rows, index)
	for _, l := range out.Rows {
		has := slices.ContainsFunc(out.Facts, func(f Fact) bool {
			return f.Target == l.Ref && (f.Field == productField || f.Field == skuField || f.Field == otherField)
		})
		if !has {
			return errors.New("row without product facts")
		}
		if err := checkArticle(l, out.Facts, index[l.Sources[0]]); err != nil {
			return err
		}
	}
	return validateExtraction(src, *out)
}

// uncovered reports a required data source that the answer neither turned into a row
// nor explained (unresolved or non-product); such an answer is asked again.
func uncovered(src []Source, out Extraction) bool {
	covered := map[string]bool{}
	for _, l := range out.Rows {
		for _, id := range l.Sources {
			covered[id] = true
		}
	}
	for _, i := range out.Unresolved {
		covered[i.Source] = true
	}
	for _, id := range out.NonProduct {
		covered[id] = true
	}
	return slices.ContainsFunc(src, func(s Source) bool { return s.Required && s.Role == dataRole && !covered[s.ID] })
}

// pruneFacts drops facts that fail verification and keeps the loss visible.
func pruneFacts(firstSource string, out *Extraction, rows map[string]Line, index map[string]Source) {
	kept := out.Facts[:0:0]
	for _, f := range out.Facts {
		err := verifyFact(f, rows, index)
		if err != nil && f.Field == customerTermField {
			// A customer term is carried to the offer verbatim: when the model's wording
			// is not in the text, keep the cited quote itself.
			repaired := f
			repaired.Value = joinQuotes(f.Evidence)
			if verifyFact(repaired, rows, index) == nil {
				f, err = repaired, nil
			}
		}
		if err == nil {
			kept = append(kept, f)
			continue
		}
		note := "Факт " + f.Field + " отброшен: " + err.Error()
		if i := slices.IndexFunc(out.Rows, func(l Line) bool { return l.Ref == f.Target }); i >= 0 {
			out.Rows[i].Questions = append(out.Rows[i].Questions, note)
		} else {
			out.Unresolved = append(out.Unresolved, Issue{Source: firstSource, Reason: note})
		}
	}
	out.Facts = kept
}

// seedCardQuantities fills the order quantity and unit from the structured card item
// when the model dropped them, and stops the line when the model's number disagrees
// with the card. The structured value is data from the platform, not a guess.
func seedCardQuantities(set *RequirementSet, in entities.QualificationInput) {
	items := map[string]entities.ProcurementItem{}
	for i, lot := range in.Card.Lots {
		for j, item := range lot.Items {
			items[fmt.Sprintf("c%d-%d", i+1, j+1)] = item
		}
	}
	rowsOf := map[string][]int{}
	for k, line := range set.Lines {
		if len(line.Sources) > 0 {
			rowsOf[line.Sources[0]] = append(rowsOf[line.Sources[0]], k)
		}
	}
	for source, ix := range rowsOf {
		if len(ix) > 1 {
			confirmSplitQuantity(set, ix, items[source])
		}
	}
	for k := range set.Lines {
		line := &set.Lines[k]
		if len(line.Sources) == 0 || len(rowsOf[line.Sources[0]]) != 1 {
			continue
		}
		if item, ok := items[line.Sources[0]]; ok {
			seedOneRow(line, item)
		}
	}
}

// seedOneRow applies the structured card quantity and unit to the only row of a position.
func seedOneRow(line *Line, item entities.ProcurementItem) {
	if item.Quantity == nil || strings.TrimSpace(*item.Quantity) == "" {
		return
	}
	qty := strings.TrimSpace(*item.Quantity)
	fact := func(field, value, quote string) Fact {
		return Fact{
			Target: line.Ref, Field: field, Value: value, Qualifier: "exact", Action: "stated",
			Evidence: []Evidence{{ID: line.Sources[0], Quote: quote}},
		}
	}
	switch have := line.Value(orderQuantityField); {
	case have == "":
		value := canonicalQuantity(qty)
		if value == "" {
			value = qty
		}
		line.Facts = append(line.Facts, fact(orderQuantityField, value, qty))
	case !sameNumber(have, qty):
		line.Questions = append(
			line.Questions,
			"Количество в карточке ("+qty+") расходится с извлечённым ("+have+")",
		)
	}
	if unit := strings.TrimSpace(item.Unit); line.Value("order_unit") == "" && recognizedUnit(unit) {
		line.Facts = append(line.Facts, fact("order_unit", unit, unit))
	}
}

var quantityToken = regexp.MustCompile(`[0-9]+(?:[.,][0-9]+)?`)

// canonicalQuantity reads one number out of "1 850,00 шт" and returns "1850";
// ranges, several numbers and no number give "".
func canonicalQuantity(s string) string {
	for {
		grouped := groupedThousands.ReplaceAllString(s, "$1$2")
		if grouped == s {
			break
		}
		s = grouped
	}
	tokens := quantityToken.FindAllString(s, 3)
	if len(tokens) != 1 {
		return ""
	}
	v, ok := amount(tokens[0])
	if !ok {
		return ""
	}
	if v.IsInt() {
		return v.Num().String()
	}
	return strings.TrimRight(strings.TrimRight(v.FloatString(4), "0"), ".")
}
func sameNumber(a, b string) bool {
	x, y := canonicalQuantity(a), canonicalQuantity(b)
	return x != "" && x == y
}

// retryableAnswer marks answers worth asking again: unusable or cut-off model output.
func retryableAnswer(code string) bool {
	return code == "model_response_invalid" || code == "model_response_incomplete"
}

var (
	markupTag    = regexp.MustCompile(`<[^>]*>`)
	targetPrefix = regexp.MustCompile(`(?i)^row_ref\s*[:=]?\s*`)
)

// normalizeTargets strips markup and a "row_ref:" prefix that the model sometimes wraps
// around a row reference, but only when the cleaned value names an existing row.
func normalizeTargets(out *Extraction, rows map[string]Line) {
	for i, f := range out.Facts {
		if _, ok := rows[f.Target]; ok {
			continue
		}
		clean := strings.TrimSpace(
			targetPrefix.ReplaceAllString(strings.TrimSpace(markupTag.ReplaceAllString(f.Target, "")), ""),
		)
		if _, ok := rows[clean]; ok {
			out.Facts[i].Target = clean
		}
	}
}

// recognizedUnit limits seeding to units the pricing layer understands, so a card unit
// such as "Упаковка" cannot turn a line that used to price into one that is refused.
func recognizedUnit(unit string) bool {
	u := strings.ToLower(strings.TrimSpace(unit))
	return u != "" && (slices.Contains(countUnits(), u) || metric(u) != "")
}

func joinQuotes(evidence []Evidence) string {
	quotes := make([]string, 0, len(evidence))
	for _, e := range evidence {
		quotes = append(quotes, strings.TrimSpace(e.Quote))
	}
	return strings.Join(quotes, " ")
}

var durationMarker = regexp.MustCompile(`(?i)(год|лет|мес|year|month)`)

var (
	quantityMarker = regexp.MustCompile(`(?i)[0-9]\s*(шт|штук|лиценз|устройств|узл|пользоват|user|licen|device|pcs)`)
	kindMarker     = regexp.MustCompile(
		`(?i)(дистрибутив|носител|подписк|поддержк|продлен|новая лиценз|renewal|subscription|support|upgrade)`,
	)
)

// flagHiddenTerms stops a line whose term, quantity or kind of delivery survives only as a
// customer term: such a condition is not compared with the catalog, and these three must be.
func flagHiddenTerms(set *RequirementSet) {
	checks := []struct {
		field, note string
		marker      *regexp.Regexp
	}{
		{"term", "Срок указан только среди условий заказчика", durationMarker},
		{orderQuantityField, "Количество указано только среди условий заказчика", quantityMarker},
		{"license_type", "Вид поставки указан только среди условий заказчика", kindMarker},
	}
	for k := range set.Lines {
		line := &set.Lines[k]
		for _, c := range checks {
			if line.Value(c.field) == "" && slices.ContainsFunc(customerTerms(*line), c.marker.MatchString) {
				line.Questions = append(line.Questions, c.note)
			}
		}
	}
}

func normalUnit(u string) string {
	spelled := strings.ToLower(strings.TrimSpace(u))
	u = strings.TrimRight(spelled, ".")
	switch {
	case slices.Contains(countUnits(), u) || slices.Contains(countUnits(), spelled):
		return "count" // шт, штука, лицензия: one spelling class
	case metric(u) != "":
		return metric(u) // узлов, устройств: the licensing metric
	}
	return u
}

// splitUnitsAgree reports that every row states the same unit and, when the card position has
// a recognised unit, that it is that unit; a missing unit never agrees, because a number of
// nodes must not be read as a number of packs.
func splitUnitsAgree(set *RequirementSet, rows []int, item entities.ProcurementItem) bool {
	want := normalUnit(item.Unit)
	if !recognizedUnit(item.Unit) {
		want = ""
	}
	first := normalUnit(set.Lines[rows[0]].Value("order_unit"))
	for _, k := range rows {
		if u := normalUnit(set.Lines[k].Value("order_unit")); u != first || (want != "" && u != want) {
			return false
		}
	}
	return want == "" || first != ""
}

// splitSumMatches reports that the rows' own quantities add up to the card quantity.
func splitSumMatches(set *RequirementSet, rows []int, quantity string) bool {
	want := canonicalQuantity(quantity)
	total := new(big.Rat)
	for _, k := range rows {
		v, ok := amount(canonicalQuantity(set.Lines[k].Value(orderQuantityField)))
		if !ok {
			return false
		}
		total.Add(total, v)
	}
	return want != "" && sameNumber(total.FloatString(4), want)
}

// confirmSplitQuantity handles one card position that the model split into several rows:
// the card quantity belongs to the whole position, so it is never copied into each row;
// the rows' own quantities must add up to it and share the unit of the position, otherwise
// every row is stopped. On agreement the rows get the unit of the card.
func confirmSplitQuantity(set *RequirementSet, rows []int, item entities.ProcurementItem) {
	if item.Quantity == nil || strings.TrimSpace(*item.Quantity) == "" {
		return
	}
	if splitUnitsAgree(set, rows, item) && splitSumMatches(set, rows, *item.Quantity) {
		if recognizedUnit(item.Unit) {
			for _, k := range rows {
				setOrderUnit(&set.Lines[k], strings.TrimSpace(item.Unit))
			}
		}
		return
	}
	for _, k := range rows {
		set.Lines[k].Questions = append(
			set.Lines[k].Questions,
			"Количество позиции карточки ("+strings.TrimSpace(
				*item.Quantity,
			)+") разбито на несколько строк, распределение или единицы не подтверждены",
		)
	}
}

// setOrderUnit puts the card unit into the row's order_unit fact.
func setOrderUnit(l *Line, unit string) {
	for i := range l.Facts {
		if l.Facts[i].Field == "order_unit" {
			l.Facts[i].Value = unit
			return
		}
	}
}

// checkArticle keeps an explicit article of the source: the row must carry a sku fact, and a
// card position that names its article accepts only that article. For a card position the whole
// source text is the first source (the row's raw is chosen by the model); a document source holds
// many rows, so only the raw is checked.
// Rejected answers are not cached by the call journal, so the gate stays strict:
// a softer last attempt would be re-checked strictly when its cached answer returns.
func checkArticle(l Line, facts []Fact, first Source) error {
	text, card := l.Raw, strings.HasPrefix(first.Address, "card/item/")
	if card {
		text = first.Text
	}
	if !hasArticleToken(text) {
		return nil
	}
	var skus []string
	for _, f := range facts {
		if f.Target == l.Ref && f.Field == skuField {
			skus = append(skus, f.Value)
		}
	}
	if len(skus) == 0 {
		return errors.New("explicit article not kept")
	}
	named := articleTokens(first.Name)
	if card && len(named) == 0 {
		// The name has no article: the product article may stand anywhere in the text, but an
		// article that is only mentioned as compatible or replaced is not the product.
		for _, v := range skus {
			if mentionedAsCompatible(first.Text, v) {
				return errors.New("article differs from the source article")
			}
		}
		return nil
	}
	if !card || len(named) == 0 {
		return nil
	}
	for _, v := range skus {
		if !slices.ContainsFunc(named, func(t string) bool { return squash(t) == squash(v) }) {
			return errors.New("article differs from the source article")
		}
	}
	return nil
}

func squash(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), ""))
}

var (
	articleCandidate = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}._/-]*[\p{L}\p{N}]`)
	productVersion   = regexp.MustCompile(`^[A-Za-z]+-[0-9]+(?:\.[0-9]+)+[A-Za-z0-9]*$`)
)

// hasArticleToken reports an article-like token (see articleTokens).
func hasArticleToken(text string) bool { return len(articleTokens(text)) > 0 }

// articleTokens returns the article-like tokens of a text (KS-500, CPEBP-NGTX, KL4050RAQFR): at
// least five characters, two capitals, and a digit or a hyphen. A row whose text
// names such an article must keep it as a sku fact; losing it would let any product with
// the same name become an exact candidate. A product version (ESXi-8.0, vSphere-7.0U3) is not one.
func articleTokens(text string) []string {
	var out []string
	for _, token := range articleCandidate.FindAllString(text, -1) {
		if productVersion.MatchString(token) {
			continue
		}
		latinCapitals, digit, lower, hyphen := 0, false, false, strings.Contains(token, "-")
		for _, r := range token {
			switch {
			case unicode.IsUpper(r) && r < unicode.MaxASCII:
				latinCapitals++
			case unicode.IsDigit(r):
				digit = true
			case unicode.IsLower(r):
				lower = true
			}
		}
		// Latin capitals plus a digit (KS-500, KL4050RAQFR), or an all-capitals hyphenated
		// code (CPEBP-NGTX). Words such as All-in-One, IP-адрес or 223-ФЗ are not articles.
		if utf8.RuneCountInString(token) >= 5 && latinCapitals >= 2 && (digit || (hyphen && !lower)) {
			out = append(out, token)
		}
	}
	return out
}

var compatibleMarker = regexp.MustCompile(
	`(?i)(совместим|взамен|вместо|заменя|замена|compatible|replaces)[^,;.()]{0,40}$`,
)

// mentionedAsCompatible reports that every occurrence of the article in the text follows a
// compatibility or replacement marker, so it names another product rather than this one.
func mentionedAsCompatible(text, article string) bool {
	found, plain := false, false
	lower, needle := strings.ToLower(text), strings.ToLower(strings.TrimSpace(article))
	for from := 0; ; {
		i := strings.Index(lower[from:], needle)
		if i < 0 {
			break
		}
		at := from + i
		found = true
		if !compatibleMarker.MatchString(text[:at]) {
			plain = true
		}
		from = at + len(needle)
	}
	return found && !plain
}
