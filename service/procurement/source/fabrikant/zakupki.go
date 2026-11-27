package fabrikant

import (
	"crypto/x509"
	_ "embed"
	"net/http"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/source"
)

const eisHost = "zakupki.gov.ru"

// The official root from https://www.gosuslugi.ru/landing/crt is scoped to EIS requests.
//
//go:embed russian_trusted_root_ca.pem
var eisRootCA []byte

func newEISClient(client *http.Client) *http.Client {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(eisRootCA) {
		panic("invalid embedded EIS root certificate")
	}
	return source.NewHostTLSClient(client, eisHost, roots)
}
