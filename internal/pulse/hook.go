package pulse

import (
	"encoding/json"
	"net/http"

	beaconlog "github.com/beacon-stack/pulse/pkg/log"

	"github.com/beacon-stack/pilot/internal/core/downloader"
	"github.com/beacon-stack/pilot/internal/core/indexer"
)

// SyncHandler returns an http.HandlerFunc that triggers an immediate
// sync of indexers and download clients from the Pulse control plane.
// Called by Pulse when configs change.
//
// POST /api/v1/hooks/pulse/sync
func (i *Integration) SyncHandler(indexerSvc *indexer.Service, dlSvc *downloader.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, `{"status":405}`, http.StatusMethodNotAllowed)
			return
		}

		ctx := beaconlog.Detach(r.Context())
		go func() {
			i.synced(ctx, "indexers", i.SyncIndexers(ctx, indexerSvc))
			i.synced(ctx, "download_clients", i.SyncDownloadClients(ctx, dlSvc))
		}()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted"})
	}
}
