package downloader

import "github.com/prometheus/client_golang/prometheus"

// Instrument counts releases handed to download clients as a metric.
// Clients are labelled by id; pilot_download_client_info gives each id
// its name. Call it once at startup.
func (s *Service) Instrument(reg prometheus.Registerer) {
	s.adds = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "pilot_download_client_adds_total",
		Help: "Releases sent to a download client, by outcome (ok, failed).",
	}, []string{"client_id", "outcome"})
	reg.MustRegister(s.adds)
}

func (s *Service) countAdd(clientID string, err error) {
	if s.adds == nil {
		return
	}
	outcome := "ok"
	if err != nil {
		outcome = "failed"
	}
	s.adds.WithLabelValues(clientID, outcome).Inc()
}
