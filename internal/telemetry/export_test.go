package telemetry

import "net/http"

// DefaultClient is the client the exporter sends with, for tests.
func (x *Exporter) DefaultClient() *http.Client { return x.client() }
