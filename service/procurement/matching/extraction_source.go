package matching

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

func (l Line) requestText() string {
	if l.SourceText != "" {
		return l.SourceText
	}
	return l.Raw
}

// keepSourceRows runs after the model span and its citations have been verified.
func keepSourceRows(out *Extraction, index map[string]Source) error {
	rowsBySource := make(map[string][]int)
	for i, row := range out.Rows {
		for _, id := range row.Sources {
			if index[id].Role == dataRole && !slices.Contains(rowsBySource[id], i) {
				rowsBySource[id] = append(rowsBySource[id], i)
			}
		}
	}
	for i := range out.Rows {
		out.Rows[i].SourceText = verifiedRowText(&out.Rows[i], index, rowsBySource, out.Facts)
	}
	for _, source := range index {
		rows := rowsBySource[source.ID]
		if len(rows) == 0 {
			continue
		}
		checkSplitDocumentOrders(out, rows, source)
		if err := checkSourceArticles(out, rows, source); err != nil {
			return err
		}
	}
	return nil
}

func verifiedRowText(row *Line, index map[string]Source, rowsBySource map[string][]int, facts []Fact) string {
	var texts []string
	for _, id := range row.Sources {
		source := index[id]
		if source.Role != dataRole {
			continue
		}
		text := source.Text
		if len(rowsBySource[id]) > 1 {
			text = splitSourceText(row, source, facts)
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n")
}

func splitSourceText(row *Line, source Source, facts []Fact) string {
	pieces := []string{row.Raw}
	conditions := readConditions(source.Text)
	for _, fact := range facts {
		if fact.Target != row.Ref {
			continue
		}
		for _, evidence := range fact.Evidence {
			if evidence.ID == source.ID && !literal(row.Raw, evidence.Quote) &&
				sharedCitationApplies(source.Text, conditions, evidence.Quote) {

				pieces = append(pieces, evidence.Quote)
			}
		}
	}
	text := strings.Join(pieces, "\n")
	if !splitConditionsAssigned(source.Text, text) {
		row.Questions = append(row.Questions, "Обязательное условие источника не отнесено к строке")
	}
	return text
}

var sourceClauseSeparator = regexp.MustCompile(`[;|\n]|\.\s+`)
var commonCondition = regexp.MustCompile(
	`(?i)^\s*(?:общ(?:ий|ая|ее|ие)\s+(?:срок|услов|требован|тип|вид)|` +
		`(?:для всех|по всем|для каждой)(?:\s+(?:строк|позиц|компонент)|\s*[:—–-]))`,
)

func sharedCitationApplies(text string, source conditions, quote string) bool {
	if explicitOrder.MatchString(quote) || explicitCapacity.MatchString(quote) {
		return false
	}
	for dimension, values := range readConditions(quote) {
		if len(values) != 0 && len(source[dimension]) > 1 {
			return false
		}
	}
	return slices.ContainsFunc(sourceClauseSeparator.Split(text, -1), func(clause string) bool {
		return commonCondition.MatchString(clause) && literal(clause, quote)
	})
}

func checkSplitDocumentOrders(out *Extraction, rows []int, source Source) {
	if len(rows) < 2 || strings.HasPrefix(source.Address, "card/item/") {
		return
	}
	if splitDocumentOrdersAssigned(out, rows, source) {
		return
	}
	for _, i := range rows {
		out.Rows[i].Questions = append(out.Rows[i].Questions, "Количество документа не распределено по строкам")
	}
}

func splitDocumentOrdersAssigned(out *Extraction, rows []int, source Source) bool {
	if !explicitOrder.MatchString(source.Text) && !explicitCapacity.MatchString(source.Text) {
		return splitNumericFactsAreLocal(out, rows, source)
	}
	unassigned, ok := outsideRowSpans(out, rows, source.Text)
	if !ok || explicitCapacity.MatchString(unassigned) {
		return false
	}
	return documentOrdersCoverTotal(out, rows, source, unassigned)
}

func splitNumericFactsAreLocal(out *Extraction, rows []int, source Source) bool {
	for _, i := range rows {
		row := out.Rows[i]
		for _, fact := range out.Facts {
			if fact.Target != row.Ref || (fact.Field != orderQuantityField && fact.Field != coverageField) {
				continue
			}
			if slices.ContainsFunc(fact.Evidence, func(e Evidence) bool {
				return e.ID == source.ID && !literal(row.Raw, e.Quote)
			}) {

				return false
			}
		}
	}
	return true
}

func outsideRowSpans(out *Extraction, rows []int, text string) (string, bool) {
	text = compact(text)
	type span struct{ start, end int }
	spans := make([]span, 0, len(rows))
	for _, i := range rows {
		raw := compact(out.Rows[i].Raw)
		start := strings.Index(text, raw)
		if start < 0 || strings.Contains(text[start+len(raw):], raw) {
			return "", false
		}
		spans = append(spans, span{start, start + len(raw)})
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var outside []string
	end := 0
	for _, s := range spans {
		if s.start < end {
			return "", false
		}
		outside = append(outside, text[end:s.start])
		end = s.end
	}
	return strings.Join(append(outside, text[end:]), " "), true
}

func documentOrdersCoverTotal(out *Extraction, rows []int, source Source, unassigned string) bool {
	if !splitNumericFactsAreLocal(out, rows, source) {
		return false
	}
	total := explicitOrder.FindAllStringSubmatch(unassigned, -1)
	if len(total) == 0 {
		return true
	}
	if len(total) != 1 || (!strings.Contains(strings.ToLower(unassigned), "всего") &&
		!strings.Contains(strings.ToLower(unassigned), "итого")) {

		return false
	}
	unit := normalUnit(total[0][2])
	var sum int64
	for _, i := range rows {
		amounts := explicitOrder.FindAllStringSubmatch(out.Rows[i].Raw, -1)
		if len(amounts) != 1 || normalUnit(amounts[0][2]) != unit {
			return false
		}
		sum += oneInt(amounts[0][1])
	}
	return sum > 0 && sum == oneInt(total[0][1])
}

const ambiguousArticleNote = "В тексте позиции несколько артикулов, выбор не подтверждён"

func checkSourceArticles(out *Extraction, rows []int, source Source) error {
	articles := primaryArticles(source)
	if len(articles) == 0 {
		return nil
	}
	if len(articles) == 1 {
		for _, i := range rows {
			if err := checkArticle(out.Rows[i], out.Facts, source); err != nil {
				return err
			}
		}
		return nil
	}
	if !splitArticlesAssigned(out, rows, articles) {
		for _, i := range rows {
			out.Rows[i].Questions = append(out.Rows[i].Questions, ambiguousArticleNote)
		}
	}
	return nil
}

func splitArticlesAssigned(out *Extraction, rows []int, articles []string) bool {
	if len(rows) < 2 {
		return false
	}
	seen := make(map[string]bool)
	for _, i := range rows {
		line := out.Rows[i]
		skus := rowArticles(line, out.Facts)
		if len(skus) != 1 || !slices.Contains(articles, skus[0]) || !rowNamesArticle(line.Raw, skus[0]) {
			return false
		}
		seen[skus[0]] = true
	}
	return len(seen) == len(articles)
}

func rowNamesArticle(raw, sku string) bool {
	raw = primaryArticleText(raw)
	return slices.ContainsFunc(append(labelledArticles(raw), articleTokens(raw)...), func(candidate string) bool {
		return squash(candidate) == sku
	})
}

func checkArticle(line Line, facts []Fact, source Source) error {
	articles := primaryArticles(source)
	if len(articles) == 0 {
		return nil
	}
	skus := rowArticles(line, facts)
	if len(skus) == 0 {
		return errors.New("explicit article not kept")
	}
	for _, sku := range skus {
		if !slices.Contains(articles, sku) {
			return errors.New("article differs from the source article")
		}
	}
	return nil
}

func rowArticles(line Line, facts []Fact) []string {
	var skus []string
	for _, fact := range facts {
		if fact.Target == line.Ref && fact.Field == skuField {
			skus = append(skus, squash(fact.Value))
		}
	}
	return skus
}

var articleLabel = regexp.MustCompile(
	`(?i)(?:^|[^\p{L}\p{N}._/-])(?:sku|артикул(?:\s+(?:товара|модуля|модели|продукта|лицензии))?|парт[ -]?номер|part[ -]?number|p/n)` +
		`(?:\s*[:№#=][\s:№#=]*|\s+)["'«“]?([\p{L}\p{N}][\p{L}\p{N}._/-]*)`,
)
var compatibilityWording = regexp.MustCompile(`(?i)(совместим|подходит\s+для|compatible\s+with)`)

func primaryArticleText(text string) string {
	var primary []string
	for _, clause := range sourceClauseSeparator.Split(text, -1) {
		primary = append(primary, primaryArticleParts(clause)...)
	}
	return strings.Join(primary, "\n")
}

func primaryArticleParts(clause string) []string {
	var primary []string
	inCompatibility, sawCompatibleArticle := false, false
	for _, part := range strings.Split(clause, ",") {
		if match := compatibilityWording.FindStringIndex(part); match != nil {
			primary = append(primary, part[:match[0]])
			reference := part[match[1]:]
			inCompatibility = true
			sawCompatibleArticle = len(labelledArticles(reference))+len(articleTokens(reference)) > 0
			continue
		}
		labelled := labelledArticles(part)
		if inCompatibility && sawCompatibleArticle && len(labelled) > 0 {
			inCompatibility = false
		}
		if !inCompatibility {
			primary = append(primary, part)
		} else if len(labelled)+len(articleTokens(part)) > 0 {
			sawCompatibleArticle = true
		}
	}
	return primary
}

func labelledArticles(text string) []string {
	var out []string
	for _, loc := range articleLabel.FindAllStringSubmatchIndex(text, -1) {
		token := strings.TrimRight(text[loc[2]:loc[3]], "./-")
		if token != "" && !isArticleLabelContinuation(token) {
			out = append(out, token)
		}
	}
	return out
}

func isArticleLabelContinuation(token string) bool {
	switch strings.ToLower(token) {
	case "модуля", "товара", "модели", "продукта", "лицензии", "не", "отсутствует":
		return true
	default:
		return false
	}
}

func primaryArticles(source Source) []string {
	name, text := primaryArticleText(source.Name), primaryArticleText(source.Text)
	articles := append(labelledArticles(name), labelledArticles(text)...)
	if len(articles) == 0 {
		articles = articleTokens(name)
	}
	if len(articles) == 0 {
		articles = articleTokens(text)
	}
	var unique []string
	for _, article := range articles {
		if article = squash(article); !slices.Contains(unique, article) {
			unique = append(unique, article)
		}
	}
	return unique
}
