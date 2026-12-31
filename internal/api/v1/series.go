package v1

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/pilot/internal/availability"
	"github.com/beacon-stack/pilot/internal/core/show"
	"github.com/beacon-stack/pilot/internal/metadata/tmdbtv"
)

// Response body shapes

type seriesBody struct {
	ID                  string     `json:"id"                               doc:"Series UUID"`
	TMDBID              int        `json:"tmdb_id"                          doc:"TMDB series ID"`
	IMDBID              string     `json:"imdb_id,omitempty"                doc:"IMDB series ID"`
	Title               string     `json:"title"                            doc:"Series title"`
	SortTitle           string     `json:"sort_title"                       doc:"Normalised sort key"`
	Year                int        `json:"year"                             doc:"First air year"`
	Overview            string     `json:"overview"                         doc:"Plot summary"`
	RuntimeMinutes      int        `json:"runtime_minutes"                  doc:"Episode runtime in minutes"`
	Genres              []string   `json:"genres"                           doc:"Genre list"`
	PosterURL           string     `json:"poster_url,omitempty"             doc:"TMDB poster path"`
	FanartURL           string     `json:"fanart_url,omitempty"             doc:"TMDB backdrop path"`
	Status              string     `json:"status"                           doc:"Series status (continuing/ended/upcoming)"`
	SeriesType          string     `json:"series_type"                      doc:"standard, anime, or daily"`
	MonitorType         string     `json:"monitor_type"                     doc:"Monitor strategy (all, future, missing, none, …)"`
	Network             string     `json:"network,omitempty"                doc:"Broadcast network"`
	AirTime             string     `json:"air_time,omitempty"               doc:"Scheduled air time"`
	Certification       string     `json:"certification,omitempty"          doc:"Age rating"`
	Monitored           bool       `json:"monitored"                        doc:"Whether the series is monitored for downloads"`
	MonitorNewSeasons   bool       `json:"monitor_new_seasons"              doc:"Whether a season announced after the series was added starts out monitored"`
	LibraryID           string     `json:"library_id"                       doc:"Parent library UUID"`
	QualityProfileID    string     `json:"quality_profile_id"               doc:"Quality profile UUID"`
	Path                string     `json:"path,omitempty"                   doc:"Absolute path on disk"`
	EpisodeCount        int64      `json:"episode_count"                    doc:"Total episode count"`
	EpisodeFileCount    int64      `json:"episode_file_count"               doc:"Episodes with a file on disk"`
	Availability        string     `json:"availability,omitempty"           doc:"Where the series stands: downloading, downloaded, wanted, available, upcoming or unmonitored (the most active state among its episodes)"`
	AvailableCount      int        `json:"available_episode_count"          doc:"Episodes on the media server, ready to watch"`
	DownloadProgress    float64    `json:"download_progress,omitempty"      doc:"0..1 for the furthest-along download while availability is downloading"`
	AddedAt             time.Time  `json:"added_at"                         doc:"When the series was added"`
	UpdatedAt           time.Time  `json:"updated_at"                       doc:"When the record was last changed"`
	MetadataRefreshedAt *time.Time `json:"metadata_refreshed_at,omitempty"  doc:"When metadata was last refreshed"`
	AlternateTitles     []string   `json:"alternate_titles,omitempty"       doc:"Alternate marketing/translated titles from TMDB used for release-title matching"`
}

type seasonBody struct {
	ID               string `json:"id"                  doc:"Season UUID"`
	SeriesID         string `json:"series_id"           doc:"Parent series UUID"`
	SeasonNumber     int    `json:"season_number"       doc:"Season number (0 = specials)"`
	Monitored        bool   `json:"monitored"           doc:"Whether this season is monitored"`
	EpisodeCount     int64  `json:"episode_count"       doc:"Total episodes in this season"`
	EpisodeFileCount int64  `json:"episode_file_count"  doc:"Episodes with a file on disk"`
	TotalSizeBytes   int64  `json:"total_size_bytes"    doc:"Sum of episode file sizes for this season"`
}

type episodeBody struct {
	ID               string  `json:"id"                         doc:"Episode UUID"`
	SeriesID         string  `json:"series_id"                  doc:"Parent series UUID"`
	SeasonID         string  `json:"season_id"                  doc:"Parent season UUID"`
	SeasonNumber     int     `json:"season_number"              doc:"Season number"`
	EpisodeNumber    int     `json:"episode_number"             doc:"Episode number"`
	AbsoluteNumber   *int    `json:"absolute_number,omitempty"  doc:"Absolute episode number (anime)"`
	AirDate          string  `json:"air_date,omitempty"         doc:"Air date (YYYY-MM-DD)"`
	Title            string  `json:"title"                      doc:"Episode title"`
	Overview         string  `json:"overview"                   doc:"Episode synopsis"`
	Monitored        bool    `json:"monitored"                  doc:"Whether this episode is monitored"`
	HasFile          bool    `json:"has_file"                   doc:"Whether a file is linked to this episode"`
	Availability     string  `json:"availability,omitempty"     doc:"Where the episode stands: available (on the media server), downloaded, downloading, wanted, upcoming or unmonitored"`
	DownloadProgress float64 `json:"download_progress,omitempty" doc:"0..1 while availability is downloading"`
	StillPath        string  `json:"still_path,omitempty"       doc:"TMDB still image path"`
	RuntimeMinutes   int     `json:"runtime_minutes,omitempty"  doc:"Episode runtime in minutes"`
	// HeldSince is set while the episode is held after its last file was
	// removed through a removal request.
	HeldSince *time.Time `json:"held_since,omitempty" doc:"Set while the episode is held: its last file was removed through a removal request, and nothing automatic (RSS, searches for missing episodes, search on add or monitor, stalled-download replacement) fetches it again until a person searches for it, grabs a release for it, restores or grabs the removed file again, or ends the hold (DELETE /api/v1/episodes/{id}/hold). A file imported for it ends the hold too"`
}

type lookupResultBody struct {
	TMDBID        int     `json:"tmdb_id"        doc:"TMDB series ID"`
	Title         string  `json:"title"          doc:"Series title"`
	OriginalTitle string  `json:"original_title" doc:"Original-language title"`
	Overview      string  `json:"overview"       doc:"Plot summary"`
	FirstAirDate  string  `json:"first_air_date" doc:"First air date"`
	Year          int     `json:"year"           doc:"First air year"`
	PosterPath    string  `json:"poster_path"    doc:"TMDB poster path"`
	BackdropPath  string  `json:"backdrop_path"  doc:"TMDB backdrop path"`
	Popularity    float64 `json:"popularity"     doc:"TMDB popularity score"`
}

// Output wrappers

type seriesOutput struct {
	Body *seriesBody
}

type seriesListOutput struct {
	Body *seriesListBody
}

type seriesListBody struct {
	Series  []*seriesBody `json:"series"`
	Total   int64         `json:"total"`
	Page    int           `json:"page"`
	PerPage int           `json:"per_page"`
}

type seriesLookupOutput struct {
	Body []*lookupResultBody
}

type seriesDeleteOutput struct{}

type seasonListOutput struct {
	Body []*seasonBody
}

type episodeListOutput struct {
	Body []*episodeBody
}

type episodeOutput struct {
	Body *episodeBody
}

type seasonOutput struct {
	Body *seasonBody
}

// Input wrappers

type lookupSeriesInput struct {
	Body struct {
		Query  string `json:"query,omitempty"   doc:"Search string (used when tmdb_id is 0)"`
		TMDBID int    `json:"tmdb_id,omitempty" doc:"Fetch a specific series by TMDB ID"`
		Year   int    `json:"year,omitempty"    doc:"Optional year filter"`
	}
}

type addSeriesInput struct {
	Body struct {
		TMDBID           int    `json:"tmdb_id"                        doc:"TMDB series ID to add"`
		LibraryID        string `json:"library_id"                     doc:"Library UUID to place the series in"`
		QualityProfileID string `json:"quality_profile_id"             doc:"Quality profile UUID"`
		Monitored        bool   `json:"monitored"                      doc:"Whether to monitor the series for downloads"`
		MonitorType      string `json:"monitor_type,omitempty"         doc:"Monitor strategy: all, future, missing, none, pilot, first_season, last_season, existing (default: all)"`
		SeriesType       string `json:"series_type,omitempty"          doc:"standard, anime, or daily (default: standard)"`
		SearchForMissing bool   `json:"search_for_missing,omitempty"   required:"false" doc:"Search in the background for the monitored episodes that have already aired"`
	}
}

type listSeriesInput struct {
	LibraryID string `query:"library_id"`
	Page      int    `query:"page"     default:"1"`
	PerPage   int    `query:"per_page" default:"50"`
}

type getSeriesInput struct {
	ID string `path:"id"`
}

type updateSeriesInput struct {
	ID   string `path:"id"`
	Body struct {
		Title             string `json:"title,omitempty"                doc:"Updated title"`
		Monitored         bool   `json:"monitored"                      doc:"Whether to monitor the series"`
		LibraryID         string `json:"library_id,omitempty"           doc:"Library UUID"`
		QualityProfileID  string `json:"quality_profile_id,omitempty"   doc:"Quality profile UUID"`
		SeriesType        string `json:"series_type,omitempty"          doc:"standard, anime, or daily"`
		Path              string `json:"path,omitempty"                 doc:"Absolute path on disk"`
		MonitorNewSeasons *bool  `json:"monitor_new_seasons,omitempty"  required:"false" doc:"Whether a season announced later starts out monitored (omit to leave unchanged)"`
	}
}

type searchMissingInput struct {
	ID   string `path:"id"`
	Body struct {
		Season *int `json:"season,omitempty" required:"false" doc:"Season number; omit to search the whole series"`
	}
}

type searchMissingOutput struct {
	Body struct {
		Queued  int    `json:"queued"  doc:"Number of episodes that will be searched for"`
		Message string `json:"message" doc:"What happens next"`
	}
}

type deleteSeriesInput struct {
	ID string `path:"id"`
}

type getSeasonListInput struct {
	ID string `path:"id"`
}

type getEpisodeListInput struct {
	ID           string `path:"id"`
	SeasonNumber int    `path:"seasonNumber"`
}

type getEpisodeInput struct {
	ID string `path:"id"`
}

type updateEpisodeInput struct {
	ID   string `path:"id"`
	Body struct {
		Monitored bool `json:"monitored" doc:"Whether this episode is monitored"`
	}
}

type updateSeasonInput struct {
	ID   string `path:"id"`
	Body struct {
		Monitored bool `json:"monitored" doc:"Whether this season (and all its episodes) is monitored"`
	}
}

// courBody is the API representation of an anime cour — a multi-cour
// anime "season" projected from the Anime-Lists XML rather than from
// the underlying TMDB-shape DB rows. See show.Cour for semantics.
type courBody struct {
	TVDBSeason       int      `json:"tvdb_season"          doc:"Cour identifier; renders as the season number in the UI (0 = specials)"`
	TMDBSeason       int      `json:"tmdb_season"          doc:"Underlying TMDB season the cour pulls episodes from (0 for specials, almost always 1 otherwise)"`
	EpisodeOffset    int      `json:"episode_offset"       doc:"Count of TMDB-season episodes before this cour; UI subtracts this for cour-relative numbering (3x48 → 3x01)"`
	Name             string   `json:"name"                 doc:"Cour name from AniDB; empty for specials"`
	Monitored        bool     `json:"monitored"            doc:"Effective monitored bit (override > parent season > true)"`
	EpisodeCount     int64    `json:"episode_count"        doc:"Episodes belonging to this cour"`
	EpisodeFileCount int64    `json:"episode_file_count"   doc:"Episodes in this cour with a file on disk"`
	TotalSizeBytes   int64    `json:"total_size_bytes"     doc:"Sum of episode-file sizes for this cour"`
	EpisodeIDs       []string `json:"episode_ids"          doc:"Episode UUIDs in TMDB-relative episode order"`
}

type courListOutput struct {
	Body []*courBody
}

type getCourListInput struct {
	ID string `path:"id"`
}

type updateCourMonitoredInput struct {
	ID         string `path:"id"`
	TVDBSeason int    `path:"tvdbSeason"`
	Body       struct {
		Monitored bool `json:"monitored" doc:"Whether this cour is monitored"`
	}
}

type courMonitoredOutput struct {
	Body *courBody
}

// Helpers

func seriesToBody(s show.Series) *seriesBody {
	return &seriesBody{
		ID:                  s.ID,
		TMDBID:              s.TMDBID,
		IMDBID:              s.IMDBID,
		Title:               s.Title,
		SortTitle:           s.SortTitle,
		Year:                s.Year,
		Overview:            s.Overview,
		RuntimeMinutes:      s.RuntimeMinutes,
		Genres:              s.Genres,
		PosterURL:           s.PosterURL,
		FanartURL:           s.FanartURL,
		Status:              s.Status,
		SeriesType:          s.SeriesType,
		MonitorType:         s.MonitorType,
		Network:             s.Network,
		AirTime:             s.AirTime,
		Certification:       s.Certification,
		Monitored:           s.Monitored,
		MonitorNewSeasons:   s.MonitorNewSeasons,
		LibraryID:           s.LibraryID,
		QualityProfileID:    s.QualityProfileID,
		Path:                s.Path,
		EpisodeCount:        s.EpisodeCount,
		EpisodeFileCount:    s.EpisodeFileCount,
		AddedAt:             s.AddedAt,
		UpdatedAt:           s.UpdatedAt,
		MetadataRefreshedAt: s.MetadataRefreshedAt,
		AlternateTitles:     s.AlternateTitles,
	}
}

func courToBody(c show.Cour) *courBody {
	return &courBody{
		TVDBSeason:       c.TVDBSeason,
		TMDBSeason:       c.TMDBSeason,
		EpisodeOffset:    c.EpisodeOffset,
		Name:             c.Name,
		Monitored:        c.Monitored,
		EpisodeCount:     c.EpisodeCount,
		EpisodeFileCount: c.EpisodeFileCount,
		TotalSizeBytes:   c.TotalSizeBytes,
		EpisodeIDs:       c.EpisodeIDs,
	}
}

func seasonToBody(s show.Season) *seasonBody {
	return &seasonBody{
		ID:               s.ID,
		SeriesID:         s.SeriesID,
		SeasonNumber:     s.SeasonNumber,
		EpisodeCount:     s.EpisodeCount,
		EpisodeFileCount: s.EpisodeFileCount,
		TotalSizeBytes:   s.TotalSizeBytes,
		Monitored:        s.Monitored,
	}
}

func episodeToBody(e show.Episode) *episodeBody {
	return &episodeBody{
		ID:             e.ID,
		SeriesID:       e.SeriesID,
		SeasonID:       e.SeasonID,
		SeasonNumber:   e.SeasonNumber,
		EpisodeNumber:  e.EpisodeNumber,
		AbsoluteNumber: e.AbsoluteNumber,
		AirDate:        e.AirDate,
		Title:          e.Title,
		Overview:       e.Overview,
		Monitored:      e.Monitored,
		HasFile:        e.HasFile,
		StillPath:      e.StillPath,
		RuntimeMinutes: e.RuntimeMinutes,
		HeldSince:      e.HeldSince,
	}
}

func lookupResultToBody(r tmdbtv.SearchResult) *lookupResultBody {
	return &lookupResultBody{
		TMDBID:        r.ID,
		Title:         r.Title,
		OriginalTitle: r.OriginalTitle,
		Overview:      r.Overview,
		FirstAirDate:  r.FirstAirDate,
		Year:          r.Year,
		PosterPath:    r.PosterPath,
		BackdropPath:  r.BackdropPath,
		Popularity:    r.Popularity,
	}
}

// mapShowError converts sentinel errors from the show service to Huma HTTP errors.
func mapShowError(err error, entityName string) error {
	switch {
	case errors.Is(err, show.ErrNotFound):
		return huma.Error404NotFound(entityName + " not found")
	case errors.Is(err, show.ErrAlreadyExists):
		return huma.Error409Conflict(entityName + " already in library")
	case errors.Is(err, show.ErrMetadataNotConfigured):
		return huma.NewError(http.StatusServiceUnavailable, "metadata provider not configured — set tmdb.api_key in config")
	default:
		return huma.NewError(http.StatusInternalServerError, "unexpected error", err)
	}
}

// Route registration

// RegisterSeriesRoutes registers all /api/v1/series, /api/v1/episodes, and
// /api/v1/seasons endpoints.
// seriesAvailability says where series and episodes stand: on the media
// server, downloading, on disk and so on.
type seriesAvailability interface {
	ForSeries(ctx context.Context, series []show.Series) map[string]availability.SeriesInfo
	ForEpisodes(ctx context.Context, series show.Series, episodes []show.Episode) map[string]availability.Info
}

// setSeriesAvailability fills in the availability fields of bodies, which
// are the bodies of series in the same order. A nil source leaves them
// empty.
func setSeriesAvailability(ctx context.Context, src seriesAvailability, series []show.Series, bodies []*seriesBody) {
	if src == nil {
		return
	}
	info := src.ForSeries(ctx, series)
	for i, sr := range series {
		if in, ok := info[sr.ID]; ok {
			bodies[i].Availability = string(in.State)
			bodies[i].AvailableCount = in.Available
			bodies[i].DownloadProgress = in.Progress
			// These counts follow the display settings (specials in or
			// out), so the card's numbers and its state agree.
			bodies[i].EpisodeCount = int64(in.Total)
			bodies[i].EpisodeFileCount = int64(in.WithFile)
		}
	}
}

// setEpisodeAvailability does the same for the episodes of one series.
func setEpisodeAvailability(ctx context.Context, src seriesAvailability, sr show.Series, episodes []show.Episode, bodies []*episodeBody) {
	if src == nil {
		return
	}
	info := src.ForEpisodes(ctx, sr, episodes)
	for i, e := range episodes {
		if in, ok := info[e.ID]; ok {
			bodies[i].Availability = string(in.State)
			bodies[i].DownloadProgress = in.Progress
		}
	}
}

func RegisterSeriesRoutes(api huma.API, showSvc *show.Service, avail seriesAvailability) {
	// POST /api/v1/series/lookup
	huma.Register(api, huma.Operation{
		OperationID:   "lookup-series",
		Method:        http.MethodPost,
		Path:          "/api/v1/series/lookup",
		Summary:       "Look up series metadata without adding to library",
		Tags:          []string{"Series"},
		DefaultStatus: http.StatusOK,
	}, func(ctx context.Context, input *lookupSeriesInput) (*seriesLookupOutput, error) {
		results, err := showSvc.Lookup(ctx, show.LookupRequest{
			Query:  input.Body.Query,
			TMDBID: input.Body.TMDBID,
			Year:   input.Body.Year,
		})
		if err != nil {
			return nil, mapShowError(err, "series")
		}
		bodies := make([]*lookupResultBody, len(results))
		for i, r := range results {
			bodies[i] = lookupResultToBody(r)
		}
		return &seriesLookupOutput{Body: bodies}, nil
	})

	// POST /api/v1/series
	huma.Register(api, huma.Operation{
		OperationID:   "add-series",
		Method:        http.MethodPost,
		Path:          "/api/v1/series",
		Summary:       "Add a series to the library",
		Tags:          []string{"Series"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, input *addSeriesInput) (*seriesOutput, error) {
		s, err := showSvc.Add(ctx, show.AddRequest{
			TMDBID:           input.Body.TMDBID,
			LibraryID:        input.Body.LibraryID,
			QualityProfileID: input.Body.QualityProfileID,
			Monitored:        input.Body.Monitored,
			MonitorType:      input.Body.MonitorType,
			SeriesType:       input.Body.SeriesType,
			SearchForMissing: input.Body.SearchForMissing,
		})
		if err != nil {
			return nil, mapShowError(err, "series")
		}
		b := seriesToBody(s)
		setSeriesAvailability(ctx, avail, []show.Series{s}, []*seriesBody{b})
		return &seriesOutput{Body: b}, nil
	})

	// GET /api/v1/series/tmdb-ids — lightweight list for "already added" detection
	huma.Register(api, huma.Operation{
		OperationID: "list-series-tmdb-ids",
		Method:      http.MethodGet,
		Path:        "/api/v1/series/tmdb-ids",
		Summary:     "List all TMDB IDs in the library",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body []int64 }, error) {
		ids, err := showSvc.ListAllTMDBIDs(ctx)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list TMDB IDs", err)
		}
		if ids == nil {
			ids = []int64{}
		}
		return &struct{ Body []int64 }{Body: ids}, nil
	})

	// GET /api/v1/series
	huma.Register(api, huma.Operation{
		OperationID: "list-series",
		Method:      http.MethodGet,
		Path:        "/api/v1/series",
		Summary:     "List series in the library",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *listSeriesInput) (*seriesListOutput, error) {
		result, err := showSvc.List(ctx, show.ListRequest{
			LibraryID: input.LibraryID,
			Page:      input.Page,
			PerPage:   input.PerPage,
		})
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list series", err)
		}
		bodies := make([]*seriesBody, len(result.Series))
		for i, s := range result.Series {
			bodies[i] = seriesToBody(s)
		}
		setSeriesAvailability(ctx, avail, result.Series, bodies)
		return &seriesListOutput{Body: &seriesListBody{
			Series:  bodies,
			Total:   result.Total,
			Page:    result.Page,
			PerPage: result.PerPage,
		}}, nil
	})

	// GET /api/v1/series/{id}
	huma.Register(api, huma.Operation{
		OperationID: "get-series",
		Method:      http.MethodGet,
		Path:        "/api/v1/series/{id}",
		Summary:     "Get a series by ID",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *getSeriesInput) (*seriesOutput, error) {
		s, err := showSvc.Get(ctx, input.ID)
		if err != nil {
			return nil, mapShowError(err, "series")
		}
		b := seriesToBody(s)
		setSeriesAvailability(ctx, avail, []show.Series{s}, []*seriesBody{b})
		return &seriesOutput{Body: b}, nil
	})

	// PUT /api/v1/series/{id}
	huma.Register(api, huma.Operation{
		OperationID: "update-series",
		Method:      http.MethodPut,
		Path:        "/api/v1/series/{id}",
		Summary:     "Update a series",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *updateSeriesInput) (*seriesOutput, error) {
		before, _ := showSvc.Get(ctx, input.ID)
		s, err := showSvc.Update(ctx, input.ID, show.UpdateRequest{
			Title:             input.Body.Title,
			Monitored:         input.Body.Monitored,
			LibraryID:         input.Body.LibraryID,
			QualityProfileID:  input.Body.QualityProfileID,
			SeriesType:        input.Body.SeriesType,
			Path:              input.Body.Path,
			MonitorNewSeasons: input.Body.MonitorNewSeasons,
		})
		if err != nil {
			return nil, mapShowError(err, "series")
		}
		logSeriesEdit(ctx, before, s)
		b := seriesToBody(s)
		setSeriesAvailability(ctx, avail, []show.Series{s}, []*seriesBody{b})
		return &seriesOutput{Body: b}, nil
	})

	// POST /api/v1/series/{id}/refresh — re-fetch the series from TMDB:
	// its own details (including alternate titles), then its seasons and
	// episodes, creating any announced since it was added. This is the
	// UI's "Refresh metadata" button; the scheduled refresh does the
	// seasons and episodes for every series twice a day.
	huma.Register(api, huma.Operation{
		OperationID: "refresh-series-metadata",
		Method:      http.MethodPost,
		Path:        "/api/v1/series/{id}/refresh",
		Summary:     "Refresh series metadata, seasons and episodes from TMDB",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *getSeriesInput) (*seriesOutput, error) {
		if _, err := showSvc.RefreshMetadata(ctx, input.ID); err != nil {
			return nil, mapShowError(err, "series")
		}
		if _, err := showSvc.RefreshEpisodes(ctx, input.ID); err != nil {
			return nil, mapShowError(err, "series")
		}
		// Read back: new episodes change the series' episode counts.
		s, err := showSvc.Get(ctx, input.ID)
		if err != nil {
			return nil, mapShowError(err, "series")
		}
		logChange(ctx, "series refreshed", "series_id", s.ID, "title", s.Title)
		b := seriesToBody(s)
		setSeriesAvailability(ctx, avail, []show.Series{s}, []*seriesBody{b})
		return &seriesOutput{Body: b}, nil
	})

	// POST /api/v1/series/{id}/search-missing: search in the background for
	// the series' monitored episodes that have aired and have no file.
	huma.Register(api, huma.Operation{
		OperationID:   "search-missing-episodes",
		Method:        http.MethodPost,
		Path:          "/api/v1/series/{id}/search-missing",
		Summary:       "Search for a series' missing episodes",
		Description:   "Queues a background search for every monitored episode that has aired and has no file, in one season or in the whole series. A season wanted in full is searched as a season pack first.",
		Tags:          []string{"Series"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, input *searchMissingInput) (*searchMissingOutput, error) {
		queued, err := showSvc.SearchMissing(ctx, input.ID, input.Body.Season)
		if err != nil {
			return nil, mapShowError(err, "series")
		}
		out := &searchMissingOutput{}
		out.Body.Queued = queued
		out.Body.Message = fmt.Sprintf("Searching for %d episodes in the background. Grabs appear in the queue as they're found.", queued)
		if queued == 0 {
			out.Body.Message = "Nothing to search."
		}
		return out, nil
	})

	// DELETE /api/v1/series/{id}
	huma.Register(api, huma.Operation{
		OperationID:   "delete-series",
		Method:        http.MethodDelete,
		Path:          "/api/v1/series/{id}",
		Summary:       "Delete a series from the library",
		Tags:          []string{"Series"},
		DefaultStatus: http.StatusNoContent,
	}, func(ctx context.Context, input *deleteSeriesInput) (*seriesDeleteOutput, error) {
		old, _ := showSvc.Get(ctx, input.ID) // for its title in the log
		if err := showSvc.Delete(ctx, input.ID); err != nil {
			return nil, mapShowError(err, "series")
		}
		logChange(ctx, "series deleted", "series_id", input.ID, "title", old.Title)
		return &seriesDeleteOutput{}, nil
	})

	// GET /api/v1/series/{id}/seasons
	huma.Register(api, huma.Operation{
		OperationID: "list-seasons",
		Method:      http.MethodGet,
		Path:        "/api/v1/series/{id}/seasons",
		Summary:     "List seasons for a series",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *getSeasonListInput) (*seasonListOutput, error) {
		seasons, err := showSvc.GetSeasons(ctx, input.ID)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list seasons", err)
		}
		bodies := make([]*seasonBody, len(seasons))
		for i, s := range seasons {
			bodies[i] = seasonToBody(s)
		}
		return &seasonListOutput{Body: bodies}, nil
	})

	// GET /api/v1/series/{id}/seasons/{seasonNumber}/episodes
	huma.Register(api, huma.Operation{
		OperationID: "list-episodes",
		Method:      http.MethodGet,
		Path:        "/api/v1/series/{id}/seasons/{seasonNumber}/episodes",
		Summary:     "List episodes in a season",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *getEpisodeListInput) (*episodeListOutput, error) {
		// Resolve the season ID by matching season_number within the series.
		seasons, err := showSvc.GetSeasons(ctx, input.ID)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to fetch seasons", err)
		}
		seasonID := ""
		for _, s := range seasons {
			if s.SeasonNumber == input.SeasonNumber {
				seasonID = s.ID
				break
			}
		}
		if seasonID == "" {
			return nil, huma.Error404NotFound("season not found")
		}

		episodes, err := showSvc.GetEpisodes(ctx, seasonID)
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list episodes", err)
		}
		bodies := make([]*episodeBody, len(episodes))
		for i, e := range episodes {
			bodies[i] = episodeToBody(e)
		}
		if sr, err := showSvc.Get(ctx, input.ID); err == nil {
			setEpisodeAvailability(ctx, avail, sr, episodes, bodies)
		}
		return &episodeListOutput{Body: bodies}, nil
	})

	// GET /api/v1/episodes/{id}
	huma.Register(api, huma.Operation{
		OperationID: "get-episode",
		Method:      http.MethodGet,
		Path:        "/api/v1/episodes/{id}",
		Summary:     "Get a single episode by UUID",
		Tags:        []string{"Episodes"},
	}, func(ctx context.Context, input *getEpisodeInput) (*episodeOutput, error) {
		ep, err := showSvc.GetEpisode(ctx, input.ID)
		if err != nil {
			if errors.Is(err, show.ErrNotFound) {
				return nil, huma.Error404NotFound("episode not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to get episode", err)
		}
		b := episodeToBody(ep)
		if sr, err := showSvc.Get(ctx, ep.SeriesID); err == nil {
			setEpisodeAvailability(ctx, avail, sr, []show.Episode{ep}, []*episodeBody{b})
		}
		return &episodeOutput{Body: b}, nil
	})

	// DELETE /api/v1/episodes/{id}/hold
	huma.Register(api, huma.Operation{
		OperationID: "end-episode-hold",
		Method:      http.MethodDelete,
		Path:        "/api/v1/episodes/{id}/hold",
		Summary:     "Fetch an episode again after its file was removed",
		Description: "Ends the episode's hold: Pilot fetches it again as usual (RSS, searches for missing episodes). Monitoring is not changed. Fine for an episode that is not held.",
		Tags:        []string{"Episodes"},
	}, func(ctx context.Context, input *getEpisodeInput) (*episodeOutput, error) {
		ep, err := showSvc.EndHold(ctx, input.ID)
		if err != nil {
			if errors.Is(err, show.ErrNotFound) {
				return nil, huma.Error404NotFound("episode not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to end the episode's hold", err)
		}
		logChange(ctx, "episode hold ended", "series_id", ep.SeriesID, "episode_id", ep.ID, "season", ep.SeasonNumber, "episode", ep.EpisodeNumber)
		b := episodeToBody(ep)
		if sr, err := showSvc.Get(ctx, ep.SeriesID); err == nil {
			setEpisodeAvailability(ctx, avail, sr, []show.Episode{ep}, []*episodeBody{b})
		}
		return &episodeOutput{Body: b}, nil
	})

	// PUT /api/v1/episodes/{id}
	huma.Register(api, huma.Operation{
		OperationID: "update-episode",
		Method:      http.MethodPut,
		Path:        "/api/v1/episodes/{id}",
		Summary:     "Update episode monitored state",
		Tags:        []string{"Episodes"},
	}, func(ctx context.Context, input *updateEpisodeInput) (*episodeOutput, error) {
		if err := showSvc.UpdateEpisodeMonitored(ctx, input.ID, input.Body.Monitored); err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to update episode", err)
		}
		ep, _ := showSvc.GetEpisode(ctx, input.ID) // for the log
		logChange(ctx, "episode monitoring changed", "series_id", ep.SeriesID, "episode_id", input.ID,
			"season", ep.SeasonNumber, "episode", ep.EpisodeNumber, "monitored", input.Body.Monitored)
		// Huma requires a Body; return a minimal acknowledgement with the ID.
		return &episodeOutput{Body: &episodeBody{ID: input.ID, Monitored: input.Body.Monitored}}, nil
	})

	// PUT /api/v1/seasons/{id}
	huma.Register(api, huma.Operation{
		OperationID: "update-season",
		Method:      http.MethodPut,
		Path:        "/api/v1/seasons/{id}",
		Summary:     "Update season monitored state (cascades to episodes)",
		Tags:        []string{"Seasons"},
	}, func(ctx context.Context, input *updateSeasonInput) (*seasonOutput, error) {
		if err := showSvc.UpdateSeasonMonitored(ctx, input.ID, input.Body.Monitored); err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to update season", err)
		}
		about := []any{"season_id", input.ID, "monitored", input.Body.Monitored}
		if eps, err := showSvc.GetEpisodes(ctx, input.ID); err == nil && len(eps) > 0 {
			about = append(about, "series_id", eps[0].SeriesID, "season", eps[0].SeasonNumber, "episodes", len(eps))
		}
		logChange(ctx, "season monitoring changed", about...)
		return &seasonOutput{Body: &seasonBody{ID: input.ID, Monitored: input.Body.Monitored}}, nil
	})

	// GET /api/v1/series/{id}/cours
	//
	// Cour-shaped projection of an anime series. Returns an empty list
	// for non-anime series (or anime series without an Anime-Lists
	// mapping) — the frontend treats that as "fall back to /seasons".
	huma.Register(api, huma.Operation{
		OperationID: "list-cours",
		Method:      http.MethodGet,
		Path:        "/api/v1/series/{id}/cours",
		Summary:     "List anime cours for a series (multi-cour shows split by Anime-Lists)",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *getCourListInput) (*courListOutput, error) {
		cours, err := showSvc.GetCours(ctx, input.ID)
		if err != nil {
			if errors.Is(err, show.ErrNotFound) {
				return nil, huma.Error404NotFound("series not found")
			}
			return nil, huma.NewError(http.StatusInternalServerError, "failed to list cours", err)
		}
		bodies := make([]*courBody, len(cours))
		for i, c := range cours {
			bodies[i] = courToBody(c)
		}
		return &courListOutput{Body: bodies}, nil
	})

	// PUT /api/v1/series/{id}/cours/{tvdbSeason}/monitored
	//
	// Sets the user's explicit cour-monitor override. Subsequent
	// GetCours calls return this value regardless of the parent TMDB
	// season's monitored bit. Episode-level monitoring is unaffected
	// (cour membership is a presentation concept, not stored).
	huma.Register(api, huma.Operation{
		OperationID: "update-cour-monitored",
		Method:      http.MethodPut,
		Path:        "/api/v1/series/{id}/cours/{tvdbSeason}/monitored",
		Summary:     "Set monitored state for a single anime cour",
		Tags:        []string{"Series"},
	}, func(ctx context.Context, input *updateCourMonitoredInput) (*courMonitoredOutput, error) {
		if err := showSvc.SetCourMonitored(ctx, input.ID, input.TVDBSeason, input.Body.Monitored); err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "failed to update cour monitored", err)
		}
		logChange(ctx, "cour monitoring changed", "series_id", input.ID, "tvdb_season", input.TVDBSeason, "monitored", input.Body.Monitored)
		return &courMonitoredOutput{Body: &courBody{
			TVDBSeason: input.TVDBSeason,
			Monitored:  input.Body.Monitored,
		}}, nil
	})
}
