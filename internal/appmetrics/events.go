package appmetrics

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/pilot/internal/events"
)

// CountEvents counts what is announced on the event bus. Grabs are not
// counted here: each is announced twice, by the search and by the
// download client. Call it once, before anything publishes.
func CountEvents(bus *events.Bus, reg prometheus.Registerer) {
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
		reg.MustRegister(c)
		return c
	}
	downloads := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "pilot_downloads_finished_total",
		Help: "Downloads that ended, by outcome (completed, failed). Stalled ones are in pilot_stalled_grabs_total.",
	}, []string{"outcome"})
	reg.MustRegister(downloads)
	completed, failed := downloads.WithLabelValues("completed"), downloads.WithLabelValues("failed")
	retries := counter("pilot_auto_search_retries_total", "Searches for another release asked for after a download failed or stalled.")
	gaveUp := counter("pilot_auto_search_gave_up_total", "Times Pilot stopped looking for another release because too many had failed or stalled in a day.")
	manual := counter("pilot_manual_imports_total", "Files imported by hand, from a folder or from Haul's history.")
	added := counter("pilot_series_added_total", "Series added to the library.")
	deleted := counter("pilot_series_deleted_total", "Series deleted from the library.")

	bus.Subscribe(func(_ context.Context, e events.Event) {
		switch e.Type {
		case events.TypeDownloadDone:
			completed.Inc()
		case events.TypeGrabFailed:
			failed.Inc()
		case events.TypeAutoSearchRetry:
			retries.Inc()
		case events.TypeGrabStalledGaveUp:
			gaveUp.Inc()
		case events.TypeImportComplete:
			// An import of something Pilot grabbed names the grab, and is in
			// pilot_imports_total.
			if id, _ := e.Data["grab_id"].(string); id == "" {
				manual.Inc()
			}
		case events.TypeShowAdded:
			added.Inc()
		case events.TypeShowDeleted:
			deleted.Inc()
		default:
		}
	})
}
