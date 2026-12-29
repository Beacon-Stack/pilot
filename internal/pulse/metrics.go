package pulse

import "github.com/prometheus/client_golang/prometheus"

// Instrument exposes the connection to Pulse and the syncs from it as
// metrics. Call it once, before StartSyncLoop.
func (i *Integration) Instrument(reg prometheus.Registerer) {
	if i == nil {
		return
	}
	if i.Client != nil {
		i.Client.Instrument(reg)
	}
	i.syncs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "pilot_pulse_syncs_total",
		Help: "Times settings were fetched from Pulse, by what was fetched (indexers, download_clients, quality_profiles, shared_settings) and outcome (ok, failed).",
	}, []string{"what", "outcome"})
	reg.MustRegister(i.syncs)
}

// synced counts one sync and hands its error back.
func (i *Integration) synced(what string, err error) error {
	if i.syncs != nil {
		outcome := "ok"
		if err != nil {
			outcome = "failed"
		}
		i.syncs.WithLabelValues(what, outcome).Inc()
	}
	return err
}
