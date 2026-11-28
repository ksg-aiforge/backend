package matching

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type Component struct {
	VATAmount  string    `json:"vatRub,omitempty"`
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
	ReplacementReason string      `json:"replacementReason,omitempty"`
	Components        []Component `json:"components"`
	Total             string      `json:"totalRub,omitempty"`
	Coverage          int64       `json:"coverage,omitempty"`
	Excess            int64       `json:"excess,omitempty"`
	VATKnown          bool        `json:"vatKnown"`
	Equivalent        bool        `json:"equivalent"`
}
type LineMatch struct {
	State      string                `json:"state"`
	Reason     string                `json:"reason,omitempty"`
	Quote      *Quote                `json:"quote,omitempty"`
	Query      entities.CatalogQuery `json:"query"`
	Candidates []int64               `json:"candidates"`
	Decisions  []Assessment          `json:"decisions,omitempty"`
	// CustomerTerms are request conditions that were not verified against the catalog.
	CustomerTerms []string `json:"customerTerms,omitempty"`
	// ManualCheck is set on an offered line that carries unverified customer terms;
	// Note is the text for the offer next to such a line.
	ManualCheck bool   `json:"manualCheck,omitempty"`
	Note        string `json:"note,omitempty"`
}

// markManualCheck flags an offered line whose customer terms the catalog cannot prove.
func markManualCheck(m *LineMatch) {
	if m.State != matchedState || len(m.CustomerTerms) == 0 {
		return
	}
	m.ManualCheck = true
	m.Note = "Условия заказчика не проверены по каталогу, требуется ручная проверка: " + strings.Join(
		m.CustomerTerms,
		"; ",
	)
}

func customerTerms(l Line) []string {
	var out []string
	for _, f := range l.Facts {
		if f.Field == customerTermField && !slices.Contains(out, f.Value) {
			out = append(out, f.Value)
		}
	}
	return out
}

func amount(s string) (*big.Rat, bool) {
	r, ok := new(big.Rat).SetString(strings.ReplaceAll(strings.TrimSpace(s), ",", "."))
	return r, ok && r.Sign() >= 0
}

// oneInt reads exactly one whole number: thousands groups ("1 850") and a zero fraction
// ("1850,00") are accepted, ranges, fractions and several numbers are not.
func oneInt(s string) int64 {
	if strings.Contains(s, "-") || strings.Contains(s, "−") {
		return 0
	}
	v, ok := amount(canonicalQuantity(s))
	if !ok || !v.IsInt() {
		return 0
	}
	n := v.Num()
	if !n.IsInt64() || n.Int64() < 1 || n.Int64() > 1_000_000_000 {
		return 0
	}
	return n.Int64()
}

var groupedThousands = regexp.MustCompile(`([0-9])[ \x{00a0}\x{202f}]([0-9]{3})\b`)
var rangeLimits = regexp.MustCompile(`([0-9]+)\s*(?:-|–|—|до)\s*([0-9]+)`)

// intRange reads a closed tier such as "50-99" or "от 50 до 99".
func intRange(s string) (int64, int64, bool) {
	for {
		grouped := groupedThousands.ReplaceAllString(s, "$1$2")
		if grouped == s {
			break
		}
		s = grouped
	}
	m := rangeLimits.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	lo, e1 := strconv.ParseInt(m[1], 10, 64)
	hi, e2 := strconv.ParseInt(m[2], 10, 64)
	return lo, hi, e1 == nil && e2 == nil && lo >= 1 && hi >= lo && hi <= 1_000_000_000
}
func metric(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "устрой"),
		strings.Contains(s, "рабочих стан"),
		strings.Contains(s, "рабочую стан"),
		strings.Contains(s, "компьютер"),
		strings.Contains(s, "пк"),
		strings.Contains(s, "device"),
		strings.Contains(s, "узл"),
		strings.Contains(s, "node"):
		return deviceMetric
	case strings.Contains(s, "пользоват"), strings.Contains(s, "user"):
		return userMetric
	case strings.Contains(s, "сервер"), strings.Contains(s, "server"):
		return serverMetric
	}
	return ""
}

// capacityRange returns the tier of a card sold per unit inside a closed range
// ("К-во узлов: от 50 до 99"). The unit count is the order, not a pack size.
func capacityRange(p entities.CatalogProduct, want string, tier [2]int64) (int64, int64) {
	for _, kv := range p.Params {
		label := strings.ToLower(kv.Name)
		if want != "" && metric(label+" "+kv.Value) != want {
			continue
		}
		if strings.Contains(label, "кол") || strings.Contains(label, "к-во") || strings.Contains(label, "capacity") ||
			strings.Contains(label, "число") {

			// Without a stated unit only an identical tier is trusted.
			if lo, hi, ok := intRange(kv.Value); ok && (want != "" || (lo == tier[0] && hi == tier[1])) {
				return lo, hi
			}
		}
	}
	return 0, 0
}

// cardTiers returns every closed unit range of a card, whatever the stated metric.
func cardTiers(p entities.CatalogProduct) [][2]int64 {
	var out [][2]int64
	for _, kv := range p.Params {
		if countedCatalogParameter(kv.Name) {
			// Any counted range is treated as a tier: an extra refusal (cores) is safe, a missed
			// upper bound (licences, addresses) would be a false offer.
			if lo, hi, ok := intRange(kv.Value); ok {
				out = append(out, [2]int64{lo, hi})
			}
		}
	}
	return out
}

func countedCatalogParameter(name string) bool {
	label := strings.ToLower(name)
	return strings.Contains(label, "кол") || strings.Contains(label, "к-во") ||
		strings.Contains(label, "capacity") || strings.Contains(label, "число")
}

// withinTiers reports that the count lies inside every counted range of the card and the
// minimum order equals the lower bound of each (a per-unit price). A card without ranges passes.
func withinTiers(p entities.CatalogProduct, count int64) bool {
	for _, tier := range cardTiers(p) {
		if int64(p.MinQuantity) != tier[0] || count < tier[0] || count > tier[1] {
			return false
		}
	}
	return true
}
func capacity(p entities.CatalogProduct, want string) int64 {
	// A named capacity must use the same licensing metric as the requirement.
	for _, kv := range p.Params {
		label := strings.ToLower(kv.Name)
		if metric(label+" "+kv.Value) != want || want == "" {
			continue
		}
		if strings.Contains(label, "кол") || strings.Contains(label, "к-во") || strings.Contains(label, "capacity") ||
			strings.Contains(label, "число") {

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
		if s == "права лицензий суммируются" || s == "допускается суммирование лицензий" ||
			(strings.EqualFold(kv.Name, "Суммирование лицензий") && s == "да") {

			return true
		}
	}
	return false
}

type licenseDemand struct {
	minimum, maximum, ordered int64
	exact                     bool
	metric                    string
}

func demandFor(l Line) (licenseDemand, bool) {
	d := licenseDemand{metric: metric(l.Value("metric"))}
	for _, f := range l.Facts {
		if f.Field != coverageField || (durationMarker.MatchString(f.Value) && metric(f.Value) == "") {
			continue // a period (warranty, term) is not a licensing capacity
		}
		m := metric(f.Value)
		if m != "" && d.metric != "" && m != d.metric {
			return d, false
		}
		if m != "" {
			d.metric = m
		}
		if lo, hi, ok := intRange(f.Value); ok {
			d.minimum, d.maximum = lo, hi
			continue
		}
		n := oneInt(f.Value)
		if n == 0 {
			return d, false
		}
		switch f.Qualifier {
		case maximumValue:
			d.maximum = n
		case minimumValue:
			d.minimum = n
		default:
			d.minimum = n
			d.exact = true
		}
	}
	return d.withOrder(l)
}

func countUnits() []string {
	return []string{
		"шт", "штука", "штук", "ед", "единица", "условная единица", "усл. ед",
		"лицензия", "лицензии", "лицензий", "licenses", "pcs",
	}
}

func (d licenseDemand) withOrder(l Line) (licenseDemand, bool) {
	if order := l.Value(orderQuantityField); order != "" {
		n := oneInt(order)
		if n == 0 {
			return d, false
		}
		u := normalUnit(l.Value(orderUnitField))
		switch u {
		case deviceMetric, userMetric, serverMetric:
			var ok bool
			if d, ok = d.orderedIn(u, n); !ok {
				return d, false
			}
		case "", countUnit:
			d.ordered = n
		default:
			return d, false
		}
	}
	return d, d.minimum > 0 || d.ordered > 0
}

// orderedIn applies an order stated in a licensing metric ("50 узлов") to the demand.
func (d licenseDemand) orderedIn(m string, n int64) (licenseDemand, bool) {
	if d.metric != "" && d.metric != m {
		return d, false
	}
	if d.maximum > 0 { // a requested range: the order must lie inside it, and then it is the stated count
		if n < d.minimum || n > d.maximum {
			return d, false
		}
		d.metric, d.minimum, d.maximum, d.exact = m, n, 0, true
		return d, true
	}
	if d.minimum != 0 && d.minimum != n {
		return d, false
	}
	d.metric, d.minimum, d.exact = m, n, true
	return d, true
}

// quantify gives the number of units to buy and the rights they cover; ok is false when no
// exact offer can be made. Every counted range of the card must hold for the unit count,
// whichever way the count was found.
func (d licenseDemand) quantify(
	l Line,
	base entities.CatalogProduct,
	extensions []entities.CatalogProduct,
) (int64, int64, bool) {

	count, covered, ok := d.units(l, base, extensions)
	return count, covered, ok && withinTiers(base, count)
}

func (d licenseDemand) units(
	l Line,
	base entities.CatalogProduct,
	extensions []entities.CatalogProduct,
) (int64, int64, bool) {

	count := max(d.ordered, 1)
	if len(cardTiers(base)) > 0 && d.minimum == 0 && d.maximum == 0 {
		// A card with counted ranges sells per unit (checked by withinTiers); otherwise the
		// price basis is unknown and no offer is made.
		return count, 0, len(extensions) == 0
	}
	if d.minimum == 0 && d.maximum == 0 {
		return count, 0, len(extensions) == 0
	}
	if n, ok, found := d.perUnitTier(base, extensions); found {
		return n, n, ok
	}
	return d.byCapacity(l, base, extensions)
}

// perUnitTier prices a card that sells per unit inside a closed range; found is false when the
// card has no range for the requested metric.
func (d licenseDemand) perUnitTier(
	base entities.CatalogProduct,
	extensions []entities.CatalogProduct,
) (int64, bool, bool) {

	lo, hi := capacityRange(base, d.metric, [2]int64{d.minimum, d.maximum})
	if hi == 0 || len(extensions) != 0 || int64(base.MinQuantity) != lo {
		return 0, false, false
	}
	switch {
	case d.maximum > 0:
		n := d.ordered // a tier gives only bounds; never guess the count from them
		return n, n >= lo && n <= hi && n >= d.minimum && n <= d.maximum, true
	case d.exact && d.minimum > 0:
		n := d.minimum // an explicitly stated number of units
		return n, (d.ordered == 0 || d.ordered == n) && n >= lo && n <= hi, true
	}
	return 0, false, false
}

// byCapacity buys whole packs (or a base licence with one add-on) until the demand is covered.
func (d licenseDemand) byCapacity(
	l Line,
	base entities.CatalogProduct,
	extensions []entities.CatalogProduct,
) (int64, int64, bool) {

	packSize := capacity(base, d.metric)
	if packSize == 0 {
		return 0, 0, false
	}
	count, covered := max(d.ordered, 1), packSize
	switch len(extensions) {
	case 0:
		if d.ordered == 0 {
			count = max(int64(base.MinQuantity), (d.minimum+packSize-1)/packSize, 1)
		}
		if count > 1 && (!l.Allowed(stackingField) || !stackable(base)) {
			return 0, 0, false
		}
		covered = packSize * count
	case 1:
		addon := extensions[0]
		extra := capacity(addon, d.metric)
		if count != 1 || extra == 0 || !l.Allowed(bundleField) || !compatible(base, addon) {
			return 0, 0, false
		}
		covered += extra
	default:
		return 0, 0, false
	}
	fits := covered >= d.minimum && (!d.exact || covered == d.minimum) && (d.maximum == 0 || covered <= d.maximum)
	return count, covered, fits
}
func component(p entities.CatalogProduct, count int64) (Component, *big.Rat) {
	c := Component{
		ProductID:  p.ProductID,
		SKU:        p.SKU,
		Name:       p.Name,
		URL:        p.URL,
		Quantity:   count,
		Price:      p.Price,
		HasVAT:     p.HasVAT,
		VATPercent: p.VATPercent,
		CheckedAt:  p.FetchedAt,
	}
	if p.Price == nil {
		return c, nil
	}
	v, ok := amount(*p.Price)
	if !ok || v.Sign() == 0 {
		return c, nil
	}
	v.Mul(v, new(big.Rat).SetInt64(count))
	c.Sum = v.FloatString(2)
	rounded, _ := new(big.Rat).SetString(c.Sum)
	switch {
	case p.HasVAT != nil && !*p.HasVAT:
		c.VATAmount = "0.00"
	case p.HasVAT != nil && *p.HasVAT && p.VATPercent != nil && *p.VATPercent >= 0 && *p.VATPercent <= 100:
		rate := int64(*p.VATPercent)
		c.VATAmount = new(big.Rat).Mul(rounded, big.NewRat(rate, 100+rate)).FloatString(2)
	}
	return c, rounded
}
func quoteOption(l Line, items []entities.CatalogProduct) (Quote, bool) {
	d, ok := demandFor(l)
	if !ok || len(items) == 0 || len(l.Questions) > 0 {
		return Quote{}, false
	}
	count, covered, ok := d.quantify(l, items[0], items[1:])
	if !ok {
		return Quote{}, false
	}
	q := Quote{Coverage: covered, Excess: covered - d.minimum, VATKnown: true}
	if d.maximum > 0 { // a per-unit tier is bought exactly as ordered
		q.Excess = 0
	}
	total := new(big.Rat)
	priced := true
	for _, p := range items {
		if p.RemovedAt != nil || count < int64(p.MinQuantity) || !withinTiers(p, count) {
			return Quote{}, false
		}
		if p.HasVAT == nil || (*p.HasVAT && (p.VATPercent == nil || *p.VATPercent < 0 || *p.VATPercent > 100)) {
			q.VATKnown = false
		}
		c, value := component(p, count)
		q.Components = append(q.Components, c)
		if value == nil {
			priced = false
		} else {
			total.Add(total, value)
		}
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
	Fact

	ID string `json:"id"`
}

const rawConsistency = "raw_consistency"

func requirements(l Line) []Requirement {
	var out []Requirement
	for _, f := range l.Facts {
		switch f.Field {
		case "partial_bid",
			equivalentField,
			stackingField,
			bundleField,
			orderQuantityField,
			orderUnitField,
			"delivery",
			"payment",
			"quote_validity",
			customerTermField:
			continue
		}
		out = append(out, Requirement{ID: fmt.Sprintf("r%d", len(out)+1), Fact: f})
	}
	return out
}
func catalogCard(p entities.CatalogProduct) Card {
	id := "p" + strconv.FormatInt(p.ProductID, 10)
	fields := []Field{
		{id + ".name", p.Name},
		{id + ".sku", p.SKU},
		{id + ".vendor", p.Vendor},
		{id + ".description", p.Description},
	}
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
func namedProductMismatch(l Line, p entities.CatalogProduct) bool {
	name := l.Value(productField)
	named := strings.ContainsAny(name, "«»\"") ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Latin, r) })
	if !named {
		return false
	}
	normalize := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, s)
	}
	needle := normalize(name)
	return needle != "" && !strings.Contains(normalize(p.Name), needle)
}
func makeOption(l Line, items []entities.CatalogProduct) (Option, bool) {
	o := Option{Mode: exactValue, Items: items}
	for _, p := range items {
		o.Cards = append(o.Cards, catalogCard(p))
	}
	sku := l.Value(skuField)
	if (sku != "" && !strings.EqualFold(sku, items[0].SKU)) || (sku == "" && namedProductMismatch(l, items[0])) {
		if !l.Allowed(equivalentField) || (l.Value(productField) == "" && l.Value(otherField) == "") {
			return o, false
		}
		o.Mode = equivalentField
	}
	for _, r := range requirements(l) {
		if o.Mode == equivalentField && r.Field == skuField {
			continue
		}
		o.Requirements = append(o.Requirements, r.ID)
	}
	if len(o.Requirements) == 0 {
		return o, false
	}
	// The raw line is always checked against the card: Extract may have kept no
	// fact for the kind of right, term or quantity that the line itself states.
	o.Requirements = append(o.Requirements, rawConsistency)
	if len(items) == 2 {
		o.Requirements = append(o.Requirements, "bundle_compatibility", "added_rights")
	}
	if q, ok := quoteOption(l, items); ok && q.Coverage > 0 {
		m := metric(l.Value(coverageField))
		if m == "" {
			m = metric(l.Value("metric"))
		}
		o.Cards[0].Fields = append(o.Cards[0].Fields, Field{"calculated.coverage", fmt.Sprintf("%d %s", q.Coverage, m)})
	}
	return o, true
}
func buildOptions(l Line, products []entities.CatalogProduct) []Option {
	var out []Option
	add := func(items ...entities.CatalogProduct) {
		o, ok := makeOption(l, items)
		if ok {
			o.ID = fmt.Sprintf("o%d", len(out)+1)
			out = append(out, o)
		}
	}
	for _, p := range products {
		if p.RemovedAt == nil && baseSKU(p) == "" {
			add(p)
		}
	}
	if !l.Allowed(bundleField) {
		return out
	}
	for _, base := range products {
		for _, extra := range products {
			if compatible(base, extra) {
				add(base, extra)
			}
		}
	}
	return out
}
