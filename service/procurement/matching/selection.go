package matching

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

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
	Line         string        `json:"line_id"`
	Raw          string        `json:"raw"`
	Requirements []Requirement `json:"requirements"`
	Options      []Option      `json:"options"`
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

func (s Selector) Match(ctx context.Context, c entities.MatchClaim, l Line) (LineMatch, error) {
	result := LineMatch{State: "needs_data"}
	if len(l.Questions) > 0 {
		result.Reason = strings.Join(l.Questions, "; ")
		return result, nil
	}
	query := entities.CatalogQuery{SKU: l.Value("sku")}
	input := struct {
		ID    string `json:"line_id"`
		Raw   string `json:"raw"`
		Facts []Fact `json:"facts"`
	}{l.Ref, l.Raw, l.Facts}
	err := s.Model.Run(ctx, c, QueryStage, input, func(b []byte) error {
		var q struct{ Specific, Broad string }
		if err := json.Unmarshal(b, &q); err != nil {
			return err
		}
		query.Specific = strings.TrimSpace(q.Specific)
		query.Broad = strings.TrimSpace(q.Broad)
		if len(query.Specific) > 1500 || query.Specific == "" || len(query.Broad) > 1500 {
			query.Specific = l.Value("product")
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
	if err != nil {
		return result, err
	}
	result.Query = query
	ids, err := s.Index.Search(ctx, query)
	if err != nil {
		return result, &Failure{"search_unavailable", true}
	}
	products, err := s.Catalog.CatalogByIDs(ctx, ids)
	if err != nil {
		return result, err
	}
	if l.Allowed("bundle") {
		for _, p := range products {
			if sku := baseSKU(p); sku != "" {
				more, e := s.Index.Search(ctx, entities.CatalogQuery{SKU: sku})
				if e != nil {
					return result, &Failure{"search_unavailable", true}
				}
				for _, id := range more {
					if !slices.Contains(ids, id) {
						ids = append(ids, id)
					}
				}
			}
		}
		products, err = s.Catalog.CatalogByIDs(ctx, ids)
		if err != nil {
			return result, err
		}
	}
	result.Candidates = ids
	options := buildOptions(l, products)
	approved, decisions, err := s.assess(ctx, c, l, options)
	if err != nil {
		return result, err
	}
	result.Decisions = decisions
	if len(approved) == 0 {
		result.State = "no_match"
		result.Reason = "В выдаче не найден товар с подтверждёнными условиями"
		for _, a := range decisions {
			for _, ch := range a.Checks {
				if ch.Verdict == "unknown" {
					result.State = "needs_data"
					result.Reason = "В карточке товара недостаточно данных: " + ch.ID
					return result, nil
				}
			}
		}
		return result, nil
	}
	fresh := map[int64]entities.CatalogProduct{}
	for _, o := range approved {
		for _, p := range o.Items {
			if _, done := fresh[p.ProductID]; done {
				continue
			}
			actual, e := s.refresh(ctx, p)
			if e != nil {
				return result, e
			}
			fresh[p.ProductID] = actual
		}
	}
	var best *Quote
	for _, o := range approved {
		changed := false
		items := make([]entities.CatalogProduct, len(o.Items))
		usable := true
		for i, old := range o.Items {
			now := fresh[old.ProductID]
			if now.RemovedAt != nil {
				usable = false
				break
			}
			items[i] = now
			changed = changed || !slices.Equal(catalogCard(old).Fields, catalogCard(now).Fields)
		}
		if !usable {
			continue
		}
		if changed {
			opts := buildOptions(l, items)
			valid, d, e := s.assess(ctx, c, l, opts)
			if e != nil {
				return result, e
			}
			result.Decisions = append(result.Decisions, d...)
			ok := false
			for _, v := range valid {
				if len(v.Items) == len(items) && v.Items[0].ProductID == items[0].ProductID {
					ok = true
				}
			}
			if !ok {
				continue
			}
		}
		q, ok := quoteOption(l, items)
		if !ok {
			continue
		}
		q.Equivalent = o.Mode == "equivalent"
		if best == nil || better(q, *best) {
			best = &q
		}
	}
	if best == nil {
		result.Reason = "Количество, условия лицензии или актуальность товара требуют проверки"
		return result, nil
	}
	result.Quote = best
	switch {
	case best.Total == "":
		result.Reason = "Цена по запросу"
	case !best.VATKnown:
		result.Reason = "Неизвестен НДС"
	default:
		result.State = "matched"
	}
	return result, nil
}
func (s Selector) refresh(ctx context.Context, p entities.CatalogProduct) (entities.CatalogProduct, error) {
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.Host != "store.softline.ru" || u.User != nil {
		return p, &Failure{"invalid_store_url", false}
	}
	page, err := s.Pages.Fetch(ctx, p.URL)
	if err != nil {
		return p, &Failure{"store_unavailable", true}
	}
	current, err := parser.Parse(page, p.URL)
	if err != nil {
		return p, &Failure{"store_card_invalid", false}
	}
	t := time.Now().UTC()
	current.FetchedAt = t
	if current.ProductID != p.ProductID || current.SKU != p.SKU {
		current.RemovedAt = &t
	}
	return current, nil
}
func (s Selector) assess(ctx context.Context, c entities.MatchClaim, l Line, options []Option) ([]Option, []Assessment, error) {
	reqs := requirements(l)
	reqs = append(reqs, Requirement{"bundle_compatibility", Fact{Field: "bundle", Value: "Правило совместимости базы и расширения"}}, Requirement{"added_rights", Fact{Field: "bundle", Value: "Подтверждённые дополнительные права"}})
	var approved []Option
	var decisions []Assessment
	for start := 0; start < len(options); {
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
		group := options[start:end]
		start = end
		var checks []Assessment
		err := s.Model.Run(ctx, c, SelectStage, selectInput{l.Ref, l.Raw, reqs, group}, func(b []byte) error {
			var v struct {
				Options []Assessment `json:"options"`
			}
			if err := json.Unmarshal(b, &v); err != nil {
				return err
			}
			if err := validateAssessments(group, v.Options); err != nil {
				return err
			}
			checks = v.Options
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		for _, o := range group {
			for _, a := range checks {
				if a.ID != o.ID {
					continue
				}
				good := true
				for _, ck := range a.Checks {
					if ck.Verdict != "yes" {
						good = false
					}
					for _, e := range ck.Evidence {
						a.Fields = append(a.Fields, Field{e.ID, e.Quote})
					}
				}
				for _, p := range o.Items {
					a.ProductIDs = append(a.ProductIDs, p.ProductID)
				}
				if good && consistent(l, o) {
					approved = append(approved, o)
				}
				decisions = append(decisions, a)
			}
		}
	}
	return approved, decisions, nil
}
func validateAssessments(opts []Option, assessments []Assessment) error {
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
		if len(a.Checks) != len(o.Requirements) {
			return errors.New("missing offer checks")
		}
		fields := map[string]string{}
		for _, card := range o.Cards {
			for _, f := range card.Fields {
				fields[f.ID] = f.Text
			}
		}
		visited := map[string]bool{}
		for _, ch := range a.Checks {
			if !slices.Contains(o.Requirements, ch.ID) || visited[ch.ID] {
				return errors.New("unexpected requirement identifier")
			}
			visited[ch.ID] = true
			if ch.Verdict != "unknown" && len(ch.Evidence) == 0 {
				return errors.New("missing catalog evidence")
			}
			for _, e := range ch.Evidence {
				if !literal(fields[e.ID], e.Quote) {
					return errors.New("unverified catalog citation")
				}
			}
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
		for _, kv := range p.Params {
			label := strings.ToLower(kv.Name)
			value := strings.ToLower(kv.Value)
			if label == "тип лицензии" {
				want := strings.ToLower(l.Value("license_type"))
				if strings.Contains(want, "продлен") && (strings.Contains(value, "базов") || strings.Contains(value, "первич")) {
					return false
				}
				if strings.Contains(want, "базов") && strings.Contains(value, "продлен") {
					return false
				}
			}
			if label == "срок действия" {
				actual := months(kv.Value)
				for _, f := range l.Facts {
					if f.Field != "term" {
						continue
					}
					n := months(f.Value)
					if n > 0 && actual > 0 && !within(actual, n, f.Qualifier) {
						return false
					}
				}
			}
		}
	}
	return true
}
func within(v, n int64, mode string) bool {
	switch mode {
	case "at_least":
		return v >= n
	case "at_most":
		return v <= n
	default:
		return v == n
	}
}
