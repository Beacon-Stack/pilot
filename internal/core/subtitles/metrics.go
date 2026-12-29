package subtitles

import "github.com/prometheus/client_golang/prometheus"

// Instrument counts the calls to Morse as a metric. Call it once, before
// the client is used.
func (c *Client) Instrument(reg prometheus.Registerer) {
	if c == nil {
		return
	}
	c.calls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "pilot_subtitle_service_calls_total",
		Help: "Times Pilot told the subtitle service about a file, by outcome (ok, failed). Not counted when the stack has no subtitle service.",
	}, []string{"outcome"})
	c.calls.WithLabelValues("ok")
	c.calls.WithLabelValues("failed")
	reg.MustRegister(c.calls)
}

func (c *Client) count(outcome string) {
	if c.calls != nil {
		c.calls.WithLabelValues(outcome).Inc()
	}
}
