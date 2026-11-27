package matching

import (
	"fmt"
	"git.limits.run/ksg/ai_forge/backend/entities"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Component struct {
	ProductID  int64     `json:"productId"`
	SKU        string    `json:"sku"`
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	Quantity   int64     `json:"quantity"`
	Price      *string   `json:"unitPriceRub"`
	Sum        string    `json:"sumRub,omitempty"`
	HasVAT     *bool     `json:"hasVat"`
	VATPercent *int      `json:"vatPercent"`
	CheckedAt  time.Time `json:"checkedAt"`
}
type Quote struct {
	Components []Component `json:"components"`
	Total      string      `json:"totalRub,omitempty"`
	Coverage   int64       `json:"coverage,omitempty"`
	Excess     int64       `json:"excess,omitempty"`
	VATKnown   bool        `json:"vatKnown"`
	Equivalent bool        `json:"equivalent"`
}
type LineMatch struct {
	State      string                `json:"state"`
	Reason     string                `json:"reason,omitempty"`
	Quote      *Quote                `json:"quote,omitempty"`
	Query      entities.CatalogQuery `json:"query"`
	Candidates []int64               `json:"candidates"`
	Decisions  []Assessment          `json:"decisions,omitempty"`
}

func amount(s string) (*big.Rat, bool) {
	r, ok := new(big.Rat).SetString(strings.ReplaceAll(strings.TrimSpace(s), ",", "."))
	return r, ok && r.Sign() >= 0
}

var integer = regexp.MustCompile(`[0-9]+`)

func oneInt(s string) int64 {
	ns := integer.FindAllString(s, 2)
	if len(ns) != 1 || strings.Contains(s, "-") || strings.Contains(s, "−") {
		return 0
	}
	n, err := strconv.ParseInt(ns[0], 10, 64)
	if err != nil || n < 1 || n > 1_000_000_000 {
		return 0
	}
	return n
}
func metric(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "устрой"), strings.Contains(s, "рабочих стан"), strings.Contains(s, "рабочую стан"), strings.Contains(s, "компьютер"), strings.Contains(s, "пк"), strings.Contains(s, "device"):
		return "device"
	case strings.Contains(s, "пользоват"), strings.Contains(s, "user"):
		return "user"
	case strings.Contains(s, "сервер"), strings.Contains(s, "server"):
		return "server"
	}
	return ""
}
func capacity(p entities.CatalogProduct, want string) int64 {
	// A named capacity must use the same licensing metric as the requirement.
	for _, kv := range p.Params {
		label := strings.ToLower(kv.Name)
		if metric(label+" "+kv.Value) != want || want == "" {
			continue
		}
		if strings.Contains(label, "кол") || strings.Contains(label, "к-во") || strings.Contains(label, "capacity") || strings.Contains(label, "число") {
			if n := oneInt(kv.Value); n > 0 {
				return n
			}
		}
	}
	return 0
}
func stackable(p entities.CatalogProduct) bool {
	for _, kv := range p.Params {
		s := strings.ToLower(strings.TrimSpace(kv.Value))
		if s == "права лицензий суммируются" || s == "допускается суммирование лицензий" || (strings.EqualFold(kv.Name, "Суммирование лицензий") && s == "да") {
			return true
		}
	}
	return false
}

// quoteOption computes quantities from confirmed licensing facts. Monetary
// arithmetic uses exact catalog decimals throughout.
func quoteOption(line Line, items []entities.CatalogProduct) (Quote, bool) {
	if len(items) < 1 || len(items) > 2 {
		return Quote{}, false
	}
	var need, maximum int64
	exact := false
	unit := metric(line.Value("metric"))
	for _, f := range line.Facts {
		if f.Field != "coverage" {
			continue
		}
		m := metric(f.Value)
		if m != "" {
			if unit != "" && m != unit {
				return Quote{}, false
			}
			unit = m
		}
		n := oneInt(f.Value)
		if n == 0 {
			return Quote{}, false
		}
		switch f.Qualifier {
		case "at_most":
			maximum = n
		case "at_least":
			need = n
		default:
			need = n
			exact = true
		}
	}
	count := int64(1)
	order := line.Value("order_qty")
	if order != "" {
		count = oneInt(order)
		if count == 0 {
			return Quote{}, false
		}
	}
	if order == "" && need == 0 {
		return Quote{}, false
	}
	var q Quote
	q.VATKnown = true
	if need > 0 || maximum > 0 {
		if count != 1 && len(items) > 1 {
			return Quote{}, false
		}
		base := capacity(items[0], unit)
		if base == 0 {
			return Quote{}, false
		}
		if len(items) == 2 {
			if !line.Allowed("bundle") || !compatible(items[0], items[1]) {
				return Quote{}, false
			}
			extra := capacity(items[1], unit)
			if extra == 0 {
				return Quote{}, false
			}
			q.Coverage = base + extra
		} else {
			if order == "" && base < need {
				count = (need + base - 1) / base
			}
			if count > 1 && (!line.Allowed("stacking") || !stackable(items[0])) {
				return Quote{}, false
			}
			q.Coverage = base * count
		}
		if q.Coverage < need || (exact && q.Coverage != need) || (maximum > 0 && q.Coverage > maximum) {
			return Quote{}, false
		}
		q.Excess = q.Coverage - need
	} else if len(items) > 1 {
		return Quote{}, false
	}
	total := new(big.Rat)
	priced := true
	for _, p := range items {
		if p.RemovedAt != nil || count < int64(p.MinQuantity) {
			return Quote{}, false
		}
		c := Component{p.ProductID, p.SKU, p.Name, p.URL, count, p.Price, "", p.HasVAT, p.VATPercent, p.FetchedAt}
		if p.HasVAT == nil || (*p.HasVAT && (p.VATPercent == nil || *p.VATPercent < 0)) {
			q.VATKnown = false
		}
		if p.Price == nil {
			priced = false
		} else {
			v, ok := amount(*p.Price)
			if !ok || v.Sign() == 0 {
				priced = false
			} else {
				v.Mul(v, new(big.Rat).SetInt64(count))
				c.Sum = v.FloatString(2)
				total.Add(total, v)
			}
		}
		q.Components = append(q.Components, c)
	}
	if priced {
		q.Total = total.FloatString(2)
	}
	return q, true
}
func better(a, b Quote) bool {
	aKnown := a.Total != "" && a.VATKnown
	bKnown := b.Total != "" && b.VATKnown
	if aKnown != bKnown {
		return aKnown
	}
	if (a.Total != "") != (b.Total != "") {
		return a.Total != ""
	}
	if a.Total != "" {
		av, _ := amount(a.Total)
		bv, _ := amount(b.Total)
		if cmp := av.Cmp(bv); cmp != 0 {
			return cmp < 0
		}
	}
	if a.Excess != b.Excess {
		return a.Excess < b.Excess
	}
	return slices.CompareFunc(a.Components, b.Components, func(a, b Component) int {
		if a.ProductID < b.ProductID {
			return -1
		}
		if a.ProductID > b.ProductID {
			return 1
		}
		return 0
	}) < 0
}

type Field struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}
type Card struct {
	ID     string  `json:"id"`
	Fields []Field `json:"fields"`
}
type Option struct {
	ID           string                    `json:"option_id"`
	Mode         string                    `json:"mode"`
	Requirements []string                  `json:"applicable_requirement_ids"`
	Cards        []Card                    `json:"components"`
	Items        []entities.CatalogProduct `json:"-"`
}
type Requirement struct {
	ID string `json:"id"`
	Fact
}

func requirements(l Line) []Requirement {
	var out []Requirement
	for _, f := range l.Facts {
		switch f.Field {
		case "partial_bid", "equivalent", "stacking", "bundle", "order_qty", "order_unit", "delivery", "payment", "quote_validity":
			continue
		}
		out = append(out, Requirement{fmt.Sprintf("r%d", len(out)+1), f})
	}
	return out
}
func catalogCard(p entities.CatalogProduct) Card {
	id := "p" + strconv.FormatInt(p.ProductID, 10)
	fields := []Field{{id + ".name", p.Name}, {id + ".sku", p.SKU}, {id + ".vendor", p.Vendor}, {id + ".description", p.Description}}
	for i, kv := range p.Params {
		fields = append(fields, Field{fmt.Sprintf("%s.param%d", id, i), kv.Name + ": " + kv.Value})
	}
	return Card{id, fields}
}
func baseSKU(p entities.CatalogProduct) string {
	for _, kv := range p.Params {
		switch strings.ToLower(strings.TrimSpace(kv.Name)) {
		case "артикул базовой лицензии", "артикул совместимой базовой лицензии", "base license sku":
			return strings.TrimSpace(kv.Value)
		}
	}
	return ""
}
func compatible(base, extra entities.CatalogProduct) bool {
	return base.SKU != "" && strings.EqualFold(baseSKU(extra), base.SKU) && base.ProductID != extra.ProductID
}
func buildOptions(l Line, products []entities.CatalogProduct) []Option {
	sku := l.Value("sku")
	var out []Option
	add := func(items []entities.CatalogProduct) {
		equal := sku == "" || strings.EqualFold(sku, items[0].SKU)
		mode := "exact"
		if !equal {
			if !l.Allowed("equivalent") || (l.Value("product") == "" && l.Value("other") == "") {
				return
			}
			mode = "equivalent"
		}
		var cards []Card
		var allowed []string
		for _, p := range items {
			cards = append(cards, catalogCard(p))
		}
		for _, r := range requirements(l) {
			if mode == "equivalent" && r.Field == "sku" {
				continue
			}
			allowed = append(allowed, r.ID)
		}
		if len(allowed) == 0 {
			return
		}
		if len(items) == 2 {
			allowed = append(allowed, "bundle_compatibility", "added_rights")
		}
		out = append(out, Option{fmt.Sprintf("o%d", len(out)+1), mode, allowed, cards, items})
	}
	for _, p := range products {
		if p.RemovedAt == nil && baseSKU(p) == "" {
			add([]entities.CatalogProduct{p})
		}
	}
	if l.Allowed("bundle") {
		for _, base := range products {
			for _, extra := range products {
				if compatible(base, extra) {
					add([]entities.CatalogProduct{base, extra})
				}
			}
		}
	}
	return out
}
