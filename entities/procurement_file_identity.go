package entities

import (
	"net/url"
	"strings"
)

// ProcurementFileIdentity identifies a source attachment within a procurement.
func ProcurementFileIdentity(file ProcurementFile) string {
	if file.ID != "" {
		return file.LotID + "\x00" + file.ID
	}
	return file.LotID + "\x00" + UnsignedProcurementURL(file.URL)
}

// UnsignedProcurementURL removes the parts of an attachment URL that can rotate.
func UnsignedProcurementURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	values := u.Query()
	for key := range values {
		normalized := strings.ToLower(key)
		switch {
		case strings.HasPrefix(normalized, "x-amz-"),
			strings.HasPrefix(normalized, "x-goog-"),
			normalized == "signature", normalized == "expires", normalized == "token":
			values.Del(key)
		}
	}
	u.RawQuery = values.Encode()
	u.Fragment = ""

	return u.String()
}
