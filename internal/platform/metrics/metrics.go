// Package metrics holds the small types shared by every service's Prometheus wiring.
package metrics

import "github.com/prometheus/client_golang/prometheus"

// Registry is what a service's handlers need from a Prometheus registry:
// somewhere to register metrics and something to serve on /metrics. A
// *prometheus.Registry satisfies it; tests wrap one to see what was registered.
type Registry interface {
	prometheus.Registerer
	prometheus.Gatherer
}
