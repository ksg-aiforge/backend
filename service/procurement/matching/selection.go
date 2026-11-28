package matching

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"git.limits.run/ksg/ai_forge/backend/service/catalog"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"

	"git.limits.run/ksg/ai_forge/backend/entities"
	"git.limits.run/ksg/ai_forge/backend/service/catalog/parser"
)

type Check struct {
	ID       string     `json:"requirement_id"`
	Verdict  string     `json:"verdict"`
	Evidence []Evidence `json:"evidence"`
}
type Assessment struct {
	ID         string  `json:"option_id"`
	Checks     []Check `json:"checks"`
	ProductIDs []int64 `json:"productIds,omitempty"`
	Fields     []Field `json:"citedFields,omitempty"`
}
type selectInput struct {
	Line         string              `json:"line_id"`
	Raw          string              `json:"raw"`
	Requirements []selectRequirement `json:"requirements"`
	Options      []Option            `json:"options"`
}

// selectRequirement is what the model sees: no citations of the request, so evidence
// can only point at catalog fields (the raw line travels separately).
type selectRequirement struct {
	ID        string `json:"id"`
	Field     string `json:"field"`
	Value     string `json:"value"`
	Qualifier string `json:"qualifier"`
	Action    string `json:"action"`
}

func selectRequirements(rs []Requirement) []selectRequirement {
	out := make([]selectRequirement, len(rs))
	for i, r := range rs {
		out[i] = selectRequirement{r.ID, r.Field, r.Value, r.Qualifier, r.Action}
	}
	return out
}

type Searcher interface {
	Search(context.Context, entities.CatalogQuery) ([]int64, error)
}
type ProductLookup interface {
	CatalogByIDs(context.Context, []int64) ([]entities.CatalogProduct, error)
}
type PublicPage interface {
	Fetch(context.Context, string) ([]byte, error)
}
type Selector struct {
	Model   Model
	Index   Searcher
	Catalog ProductLookup
	Pages   PublicPage
}

func (s Selector) query(ctx context.Context, c entities.MatchClaim, l Line) (entities.CatalogQuery, error) {
	query := entities.CatalogQuery{SKU: l.Value(skuField)}
	input := struct {
		ID    string `json:"line_id"`
		Raw   string `json:"raw"`
		Facts []Fact `json:"facts"`
	}{l.Ref, l.Raw, l.Facts}
	err := s.Model.Run(ctx, c, QueryStage, input, func(b []byte) error {
		var q struct {
			Specific string `json:"specific"`
			Broad    string `json:"broad"`
		}
		if err := json.Unmarshal(b, &q); err != nil {
			return err
		}
		query.Specific = strings.TrimSpace(q.Specific)
		query.Broad = strings.TrimSpace(q.Broad)
		if len(query.Specific) > 1500 || query.Specific == "" || len(query.Broad) > 1500 {
			query.Specific = l.Value(productField)
			query.Broad = query.Specific
		}
		if query.Specific == "" {
			query.Specific = query.SKU
		}
		if query.Specific == "" {
			return errors.New("empty catalog query")
		}
		return nil
	})
	if query.SKU != "" && !l.Allowed(equivalentField) && !l.Allowed(bundleField) {
		query.Specific, query.Broad = "", ""
	}
	return query, err
}

func (s Selector) find(
	ctx context.Context,
	l Line,
	q entities.CatalogQuery,
) ([]int64, []entities.CatalogProduct, error) {

	ids, err := s.Index.Search(ctx, q)
	if err != nil {
		return nil, nil, &StageError{"search_unavailable", true}
	}
	products, err := s.Catalog.CatalogByIDs(ctx, ids)
	if err != nil || !l.Allowed(bundleField) {
		return ids, products, err
	}
	seen := map[string]bool{}
	for _, p := range products {
		sku := baseSKU(p)
		if sku == "" || seen[sku] {
			continue
		}
		seen[sku] = true
		more, e := s.Index.Search(ctx, entities.CatalogQuery{SKU: sku})
		if e != nil {
			return nil, nil, &StageError{"search_unavailable", true}
		}
		for _, id := range more {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	products, err = s.Catalog.CatalogByIDs(ctx, ids)
	return ids, products, err
}
func (s Selector) Match(ctx context.Context, c entities.MatchClaim, l Line) (LineMatch, error) {
	result := LineMatch{State: needsData, CustomerTerms: customerTerms(l)}
	if l.Value(productField) == "" && l.Value(skuField) == "" && l.Value(otherField) == "" {
		result.Reason = "Не установлены продукт или требования для поиска"
		return result, nil
	}
	if len(l.Questions) > 0 {
		result.Reason = strings.Join(l.Questions, "; ")
		return result, nil
	}
	q, err := s.query(ctx, c, l)
	if err != nil {
		return result, err
	}
	result.Query = q
	ids, products, err := s.find(ctx, l, q)
	if err != nil {
		return result, err
	}
	result.Candidates = ids
	approved, decisions, err := s.assess(ctx, c, l, buildOptions(l, products))
	if err != nil {
		return result, err
	}
	result.Decisions = decisions
	if len(approved) == 0 {
		result.State, result.Reason = noOffer(l, decisions)
		return result, nil
	}
	fresh, err := s.refreshApproved(ctx, approved)
	if err != nil {
		return result, err
	}
	err = s.pickQuote(ctx, c, l, approved, fresh, &result)
	markManualCheck(&result)
	return result, err
}

func (s Selector) pickQuote(
	ctx context.Context,
	c entities.MatchClaim,
	l Line,
	approved []Option,
	fresh map[int64]entities.CatalogProduct,
	result *LineMatch,
) error {

	var exact *Quote
	for _, o := range approved {
		quote, updated, e := s.priceChecked(ctx, c, l, o, fresh)
		if e != nil {
			return e
		}
		result.Decisions = append(result.Decisions, updated...)
		if quote != nil && !quote.Equivalent && (exact == nil || better(*quote, *exact)) {
			exact = quote
		}
		if quote != nil && (result.Quote == nil || better(*quote, *result.Quote)) {
			result.Quote = quote
		}
	}
	if result.Quote != nil && result.Quote.Equivalent {
		result.Quote.ReplacementReason = replacementReason(exact, *result.Quote)
	}
	switch {
	case result.Quote == nil:
		result.Reason = "Количество, условия лицензии или актуальность товара требуют проверки"
	case result.Quote.Total == "":
		result.Reason = "Цена по запросу"
	case !result.Quote.VATKnown:
		result.Reason = "Неизвестен НДС"
	default:
		result.State = matchedState
	}
	return nil
}
func replacementReason(exact *Quote, selected Quote) string {
	switch {
	case exact == nil:
		return "Эквивалент: точный товар с подтверждёнными условиями не найден"
	case exact.Total == "":
		return "Эквивалент: цена точного товара неизвестна"
	case !exact.VATKnown:
		return "Эквивалент: у точного товара не подтверждён НДС"
	case exact.Total == selected.Total:
		return "Эквивалент: выбран среди вариантов с одинаковой стоимостью"
	default:
		return "Эквивалент: минимальная полная стоимость строки"
	}
}
func noOffer(l Line, decisions []Assessment) (string, string) {
	names := map[string]string{}
	for _, r := range requirements(l) {
		names[r.ID] = r.Field + " " + r.Value
	}
	for _, a := range decisions {
		for _, check := range a.Checks {
			if check.Verdict == unknownVerdict {
				return needsData, "Не подтверждено требование: " + names[check.ID]
			}
		}
	}
	for _, a := range decisions {
		for _, check := range a.Checks {
			if check.Verdict == noVerdict {
				return "no_match", "Найденный товар не соответствует требованию: " + names[check.ID]
			}
		}
	}
	return "no_match", "В выдаче не найден товар с подтверждёнными условиями"
}
func (s Selector) refreshApproved(ctx context.Context, approved []Option) (map[int64]entities.CatalogProduct, error) {
	fresh := map[int64]entities.CatalogProduct{}
	for _, o := range approved {
		for _, p := range o.Items {
			if _, ok := fresh[p.ProductID]; ok {
				continue
			}
			now, e := s.refresh(ctx, p)
			if e != nil {
				return nil, e
			}
			fresh[p.ProductID] = now
		}
	}
	return fresh, nil
}

func (s Selector) priceChecked(
	ctx context.Context,
	c entities.MatchClaim,
	l Line,
	o Option,
	fresh map[int64]entities.CatalogProduct,
) (*Quote, []Assessment, error) {

	items := make([]entities.CatalogProduct, len(o.Items))
	changed := false
	for i, old := range o.Items {
		now := fresh[old.ProductID]
		if now.RemovedAt != nil {
			return nil, nil, nil
		}
		items[i] = now
		changed = changed || !slices.Equal(catalogCard(old).Fields, catalogCard(now).Fields)
	}
	var decisions []Assessment
	if changed {
		updated, ok := makeOption(l, items)
		if !ok {
			return nil, nil, nil
		}
		updated.ID = o.ID
		valid, d, err := s.assess(ctx, c, l, []Option{updated})
		if err != nil {
			return nil, nil, err
		}
		if len(valid) == 0 {
			return nil, d, nil
		}
		decisions = d
	}
	q, ok := quoteOption(l, items)
	if !ok {
		return nil, decisions, nil
	}
	q.Equivalent = o.Mode == equivalentField
	return &q, decisions, nil
}
func (s Selector) refresh(ctx context.Context, p entities.CatalogProduct) (entities.CatalogProduct, error) {
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.Host != "store.softline.ru" || u.User != nil {
		return p, &StageError{"invalid_store_url", false}
	}
	page, err := s.Pages.Fetch(ctx, p.URL)
	if err != nil {
		var he *source.HTTPError
		if errors.Is(err, catalog.ErrRedirected) ||
			(errors.As(err, &he) && (he.Status == http.StatusNotFound || he.Status == http.StatusGone)) {

			t := time.Now().UTC()
			p.RemovedAt = &t
			return p, nil
		}
		transient := he == nil || he.Status >= 500 || he.Status == http.StatusTooManyRequests
		return p, &StageError{"store_unavailable", transient}
	}
	current, err := parser.Parse(page, p.URL)
	if err != nil {
		return p, &StageError{"store_card_invalid", false}
	}
	t := time.Now().UTC()
	current.FetchedAt = t
	if current.ProductID != p.ProductID || current.SKU != p.SKU {
		current.RemovedAt = &t
	}
	return current, nil
}

func (s Selector) assess(
	ctx context.Context,
	c entities.MatchClaim,
	l Line,
	options []Option,
) ([]Option, []Assessment, error) {

	reqs := requirements(l)
	reqs = append(
		reqs,
		Requirement{
			ID:   "bundle_compatibility",
			Fact: Fact{Field: bundleField, Value: "Правило совместимости базы и расширения"},
		},
		Requirement{ID: "added_rights", Fact: Fact{Field: bundleField, Value: "Подтверждённые дополнительные права"}},
		Requirement{
			ID:   rawConsistency,
			Fact: Fact{Field: otherField, Value: rawConsistencyText},
		},
	)
	var approved []Option
	var decisions []Assessment
	facts := make(map[string]Fact, len(reqs))
	for _, requirement := range reqs {
		facts[requirement.ID] = requirement.Fact
	}
	for start := 0; start < len(options); {
		end := windowEnd(options, start)
		group := options[start:end]
		start = end
		var checks []Assessment
		err := s.Model.Run(
			ctx,
			c,
			SelectStage,
			selectInput{l.Ref, l.requestText(), selectRequirements(reqs), group},
			func(b []byte) error {
				var v struct {
					Options []Assessment `json:"options"`
				}
				if err := json.Unmarshal(b, &v); err != nil {
					return err
				}
				v.Options = downgradeUnsupported(group, v.Options, l, facts)
				if err := validateAssessments(group, v.Options, l.requestText()); err != nil {
					return err
				}
				checks = v.Options
				return nil
			},
		)
		if err != nil {
			return nil, nil, err
		}
		byID := map[string]Assessment{}
		for _, a := range checks {
			byID[a.ID] = a
		}
		for _, o := range group {
			a, good := summarize(l, o, byID[o.ID])
			if good {
				approved = append(approved, o)
			}
			decisions = append(decisions, a)
		}
	}
	return approved, decisions, nil
}
func windowEnd(options []Option, start int) int {
	end := start
	size := 0
	for end < len(options) && end-start < 8 {
		raw, _ := json.Marshal(options[end])
		if end > start && size+len(raw) > 30000 {
			break
		}
		size += len(raw)
		end++
	}
	return end
}
func summarize(l Line, o Option, a Assessment) (Assessment, bool) {
	good := consistent(l, o)
	for _, ch := range a.Checks {
		if ch.Verdict != yesVerdict {
			good = false
		}
		for _, e := range ch.Evidence {
			a.Fields = append(a.Fields, Field{e.ID, e.Quote})
		}
	}
	for _, p := range o.Items {
		a.ProductIDs = append(a.ProductIDs, p.ProductID)
	}
	return a, good
}
func validateAssessments(opts []Option, assessments []Assessment, raw string) error {
	if len(opts) != len(assessments) {
		return errors.New("missing offer assessment")
	}
	seen := map[string]bool{}
	for _, a := range assessments {
		ix := slices.IndexFunc(opts, func(o Option) bool { return o.ID == a.ID })
		if ix < 0 || seen[a.ID] {
			return errors.New("unexpected offer identifier")
		}
		seen[a.ID] = true
		o := opts[ix]
		if err := validateChecks(o, a.Checks, raw); err != nil {
			return err
		}
	}
	return nil
}
func validateChecks(o Option, checks []Check, raw string) error {
	if len(checks) != len(o.Requirements) {
		return errors.New("missing offer checks")
	}
	fields := map[string]string{}
	for _, card := range o.Cards {
		for _, f := range card.Fields {
			fields[f.ID] = f.Text
		}
	}
	visited := map[string]bool{}
	for _, ch := range checks {
		if !slices.Contains(o.Requirements, ch.ID) || visited[ch.ID] {
			return errors.New("unexpected requirement identifier")
		}
		visited[ch.ID] = true
		if ch.Verdict != unknownVerdict && len(ch.Evidence) == 0 {
			return errors.New("missing catalog evidence")
		}
		for _, e := range ch.Evidence {
			if !citationHolds(ch, fields, raw, e) {
				return errors.New("unverified catalog citation")
			}
		}
		if ch.Verdict == noVerdict && len(catalogQuotes(ch.Evidence, fields)) == 0 {
			return errors.New("refusal without catalog evidence")
		}
	}
	return nil
}
func months(v string) int64 {
	s := strings.ToLower(v)
	n := oneInt(s)
	if n == 0 {
		return 0
	}
	switch {
	case strings.Contains(s, "мес"), strings.Contains(s, "month"):
		return n
	case strings.Contains(s, "год"), strings.Contains(s, "лет"), strings.Contains(s, "year"):
		return 12 * n
	}
	return 0
}
func consistent(l Line, o Option) bool {
	for _, p := range o.Items {
		if !compatibleTerms(l, p) {
			return false
		}
	}
	return true
}
func compatibleTerms(l Line, p entities.CatalogProduct) bool {
	want := strings.ToLower(l.Value(licenseTypeField))
	for _, field := range catalogCard(p).Fields {
		if catalogueReference.MatchString(field.Text) || ambiguousCatalogWording.MatchString(field.Text) {
			continue
		}
		value := strings.ToLower(strings.ReplaceAll(field.Text, "ё", "е"))
		if strings.Contains(want, "продлен") &&
			isBaseLicenseWording(value) {

			return false
		}
		if strings.Contains(want, "базов") && strings.Contains(value, "продлен") {
			return false
		}
	}
	expected := expectedConditions(l)
	for _, kv := range p.Params {
		if strings.Contains(strings.ToLower(kv.Name), "срок") &&
			durationDescribesOffer(kv.Name+": "+kv.Value, expected) {

			if !validTerm(l, kv.Value) {
				return false
			}
		}
	}
	return true
}
func validTerm(l Line, value string) bool {
	actual := months(value)
	for _, f := range l.Facts {
		n := months(f.Value)
		if f.Field == termField && n > 0 && actual > 0 && !within(actual, n, f.Qualifier) {
			return false
		}
	}
	return true
}
func within(v, n int64, mode string) bool {
	switch mode {
	case minimumValue:
		return v >= n
	case maximumValue:
		return v <= n
	default:
		return v == n
	}
}

// downgradeUnsupported turns a check whose evidence is not a literal quote of the
// option's own catalog fields into "unknown" instead of rejecting the whole answer.
// Approval still needs every check to be "yes" with verified catalog quotes, so this
// can only turn a technical failure into "not enough data", never into an offer.
func downgradeUnsupported(opts []Option, as []Assessment, line Line, facts map[string]Fact) []Assessment {
	for i, a := range as {
		ix := slices.IndexFunc(opts, func(o Option) bool { return o.ID == a.ID })
		if ix >= 0 {
			verifyOptionEvidence(opts[ix], as[i].Checks, line, facts)
		}
	}
	return as
}

func verifyOptionEvidence(option Option, checks []Check, line Line, facts map[string]Fact) {
	fields := map[string]string{}
	for _, card := range option.Cards {
		for _, field := range card.Fields {
			fields[field.ID] = field.Text
		}
	}
	var confirmed []Evidence
	for i, ch := range checks {
		if ch.ID == rawConsistency {
			continue
		}
		checks[i] = vouchedCheck(ch, facts[ch.ID], line, option, fields, nil)
		if checks[i].Verdict == yesVerdict {
			confirmed = append(confirmed, checks[i].Evidence...)
		}
	}
	for i, ch := range checks {
		if ch.ID == rawConsistency {
			checks[i] = vouchedCheck(ch, facts[ch.ID], line, option, fields, confirmed)
		}
	}
}

func vouchedCheck(
	ch Check, fact Fact, line Line, option Option, fields map[string]string, confirmed []Evidence,
) Check {

	raw := line.requestText()
	if ch.Verdict == noVerdict {
		ch.Evidence = ownSourceForRequestQuotes(ch.Evidence, fields, raw)
	}
	if slices.ContainsFunc(ch.Evidence, func(e Evidence) bool { return !citationHolds(ch, fields, raw, e) }) ||
		!checkEvidenceSupports(ch, fact, line, option, fields, confirmed) {

		ch.Verdict, ch.Evidence = unknownVerdict, nil
	}
	return ch
}

func checkEvidenceSupports(
	ch Check, fact Fact, line Line, option Option, fields map[string]string, confirmed []Evidence,
) bool {

	if ch.Verdict == unknownVerdict {
		return true
	}
	quotes := catalogQuotes(ch.Evidence, fields)
	if len(quotes) == 0 {
		return false
	}
	if ch.Verdict == yesVerdict {
		quotes = append(quotes, confirmed...)
	}
	return typedEvidenceSupports(ch, fact, line, option, quotes, fields)
}

// citationHolds accepts a literal quote of the option's catalog field. A refusal ("no")
// may also quote the request line itself: it can only block an offer, never create one.
func citationHolds(ch Check, fields map[string]string, raw string, e Evidence) bool {
	return literal(fields[e.ID], e.Quote) || (ch.Verdict == noVerdict && e.ID == requestSource && literal(raw, e.Quote))
}

// requestSource is the source id under which a quote of the request line is kept.
const requestSource = "request"

func catalogQuotes(evidence []Evidence, fields map[string]string) []Evidence {
	var quotes []Evidence
	for _, e := range evidence {
		if literal(fields[e.ID], e.Quote) {
			quotes = append(quotes, e)
		}
	}
	return quotes
}

// ownSourceForRequestQuotes re-labels quotes that are not in the cited card field but are
// in the request line, so a quote of the request is never stored as a catalog citation.
func ownSourceForRequestQuotes(evidence []Evidence, fields map[string]string, raw string) []Evidence {
	out := make([]Evidence, len(evidence))
	for i, e := range evidence {
		if !literal(fields[e.ID], e.Quote) && literal(raw, e.Quote) {
			e.ID = requestSource
		}
		out[i] = e
	}
	return out
}

// isBaseLicenseWording matches a base (non-renewal) licence, not marketing words such as
// "базовый функционал".
func isBaseLicenseWording(value string) bool {
	for _, w := range []string{"базовая лиценз", "базовой лиценз", "базовую лиценз", "базовые лиценз", "первичная лиценз", "base license"} {
		if strings.Contains(value, w) {
			return true
		}
	}
	return false
}

const rawConsistencyText = "Исходная строка заявки (raw) не противоречит карточке по объекту поставки и виду права, " +
	"сроку и количеству. Лицензия на право использования, дистрибутив или носитель, подписка, " +
	"техническая поддержка и услуга — разные объекты: их несовпадение — no"
