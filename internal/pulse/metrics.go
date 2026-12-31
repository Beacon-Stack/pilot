package pulse

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
)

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

// synced counts one sync and logs its failure, or that it works again: a
// Pulse that stays away is said once, not at every sync.
func (i *Integration) synced(ctx context.Context, what string, err error) {
	if i.syncs != nil {
		outcome := "ok"
		if err != nil {
			outcome = "failed"
		}
		i.syncs.WithLabelValues(what, outcome).Inc()
	}
	if err != nil {
		i.failing.Failed(ctx, what, err, "pulse: sync failed", "what", what)
		return
	}
	i.failing.OK(ctx, what, "pulse: sync works again", "what", what)
}
