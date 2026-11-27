package matching

const (
	dataRole           = "data"
	contextRole        = "context"
	amendedFact        = "amended"
	minimumValue       = "at_least"
	maximumValue       = "at_most"
	coverageField      = "coverage"
	equivalentField    = "equivalent"
	bundleField        = "bundle"
	orderQuantityField = "order_qty"
	needsData          = "needs_data"
	matchedState       = "matched"
	unknownVerdict     = "unknown"
)

const (
	stackingField     = "stacking"
	permissionAllowed = "allowed"
)

const skuField = "sku"

// customerTermField holds legal formulas, registry numbers and dates of the request that
// the catalog cannot prove; they are passed on to the offer, not checked by Select.
const customerTermField = "customer_term"

const productField = "product"
const otherField = "other"
