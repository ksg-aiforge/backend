package matching

const (
	lotTarget           = "lot"
	deviceMetric        = "device"
	userMetric          = "user"
	serverMetric        = "server"
	countUnit           = "count"
	statedFact          = "stated"
	dataRole            = "data"
	contextRole         = "context"
	amendedFact         = "amended"
	minimumValue        = "at_least"
	maximumValue        = "at_most"
	coverageField       = "coverage"
	equivalentField     = "equivalent"
	bundleField         = "bundle"
	orderQuantityField  = "order_qty"
	orderUnitField      = "order_unit"
	exactValue          = "exact"
	needsData           = "needs_data"
	matchedState        = "matched"
	unknownVerdict      = "unknown"
	yesVerdict          = "yes"
	noVerdict           = "no"
	termField           = "term"
	licenseTypeField    = "license_type"
	modelInvalidCode    = "model_response_invalid"
	modelIncompleteCode = "model_response_incomplete"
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
