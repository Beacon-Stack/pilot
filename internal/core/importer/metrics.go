package importer

import (
	"errors"

	"github.com/prometheus/client_golang/prometheus"
)

// Instrument counts import attempts as a metric. Call it once at
// startup, before Subscribe.
func (s *Service) Instrument(reg prometheus.Registerer) {
	s.imports = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "pilot_imports_total",
		Help: "Attempts to import a finished download, retries included, by outcome: imported, failed (tried again later), or unimportable (its content can never import, so the release is blocklisted).",
	}, []string{"outcome"})
	for _, outcome := range []string{"imported", "failed", "unimportable"} {
		s.imports.WithLabelValues(outcome)
	}
	reg.MustRegister(s.imports)
}

func (s *Service) countImport(err error) {
	if s.imports == nil {
		return
	}
	outcome := "imported"
	switch {
	case err == nil:
	case errors.Is(err, ErrUnimportableContent):
		outcome = "unimportable"
	default:
		outcome = "failed"
	}
	s.imports.WithLabelValues(outcome).Inc()
}
