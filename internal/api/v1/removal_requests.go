package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/beacon-stack/pilot/internal/core/removal"
)

type removalRequestBody struct {
	ID             string     `json:"id"`
	Path           string     `json:"path" doc:"The file to remove"`
	SizeBytes      int64      `json:"size_bytes" doc:"Its size when it was marked"`
	Reason         string     `json:"reason" enum:"duplicate_title,duplicate_identical,other"`
	Note           string     `json:"note,omitempty" doc:"What the requester said about it"`
	KeepPath       string     `json:"keep_path,omitempty" doc:"The copy that is kept, when this one is a duplicate"`
	AlsoPaths      []string   `json:"also_paths" doc:"Other names of the file (hard links) inside the libraries, removed with it after it is in the recycle bin"`
	RequestedBy    string     `json:"requested_by,omitempty" doc:"The app that marked it, such as atlas"`
	Status         string     `json:"status" enum:"pending,checking,removed,dismissed" doc:"checking: a person approved it and the file is being checked and moved to the recycle bin; it ends removed, or pending with last_error"`
	LastError      string     `json:"last_error,omitempty" doc:"Why the last attempt to remove it left it alone"`
	CreatedAt      time.Time  `json:"created_at"`
	ResolvedAt     *time.Time `json:"resolved_at,omitempty"`
	EpisodeFileID  string     `json:"episode_file_id,omitempty" doc:"Pilot's record of the file, while it has one"`
	EpisodeID      string     `json:"episode_id,omitempty"`
	SeriesID       string     `json:"series_id,omitempty"`
	SeriesTitle    string     `json:"series_title,omitempty"`
	SeasonNumber   int        `json:"season_number,omitempty"`
	EpisodeNumber  int        `json:"episode_number,omitempty"`
	EpisodeTitle   string     `json:"episode_title,omitempty"`
	OnlyFile       bool       `json:"only_file" doc:"It is the episode's one file: removing it leaves the episode without any"`
	LinkCount      int64      `json:"link_count,omitempty" doc:"How many names the file has on disk (hard links), while it waits"`
	NamesElsewhere int64      `json:"names_elsewhere,omitempty" doc:"How many names of the file the request does not remove: link_count - 1 - len(also_paths), while it waits. Usually the download still being seeded. Above 0, removing the file frees no space until those are gone too"`
	RemovedFileID  string     `json:"removed_file_id,omitempty" doc:"The record of the removed file, once removed: see /api/v1/removed-files"`
}

func toRemovalRequestBody(r removal.Request) *removalRequestBody {
	return &removalRequestBody{
		ID: r.ID, Path: r.Path, SizeBytes: r.SizeBytes, Reason: r.Reason, Note: r.Note, KeepPath: r.KeepPath,
		RequestedBy: r.RequestedBy, Status: r.Status, LastError: r.LastError, CreatedAt: r.CreatedAt,
		ResolvedAt: r.ResolvedAt, EpisodeFileID: r.EpisodeFileID, EpisodeID: r.EpisodeID, SeriesID: r.SeriesID,
		SeriesTitle: r.SeriesTitle, SeasonNumber: r.SeasonNumber, EpisodeNumber: r.EpisodeNumber, EpisodeTitle: r.EpisodeTitle,
		OnlyFile: r.OnlyFile, LinkCount: r.LinkCount, NamesElsewhere: r.NamesElsewhere, RemovedFileID: r.RemovedFileID,
		AlsoPaths: nonNil(r.AlsoPaths),
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

type removalRequestCreateInput struct {
	Body struct {
		Path         string   `json:"path" doc:"Absolute path of a file Pilot tracks, inside one of Pilot's library folders"`
		SizeBytes    int64    `json:"size_bytes" doc:"The file's size; a file of another size is refused"`
		ModifiedAtNs int64    `json:"modified_at_ns,omitempty" doc:"Its modification time in nanoseconds since 1970; checked when given"`
		Reason       string   `json:"reason,omitempty" enum:"duplicate_title,duplicate_identical,other"`
		Note         string   `json:"note,omitempty" maxLength:"500"`
		KeepPath     string   `json:"keep_path,omitempty" doc:"The copy that is kept. Required for duplicate_identical, where the two are compared in full before one is removed. It must be another file, not this one reached through a symbolic link"`
		AlsoPaths    []string `json:"also_paths,omitempty" maxItems:"8" doc:"Other names of the same file (hard links) inside the libraries, removed with it. Each must be a plain file inside a library folder and the same file as path; checked when the request is made and again when it is approved. They need no record in Pilot. Marking the file again replaces them"`
		RequestedBy  string   `json:"requested_by,omitempty" maxLength:"64"`
	}
}

type removalRequestOutput struct {
	Body *removalRequestBody
}

type removalRequestListInput struct {
	Status string `query:"status" default:"pending" enum:"pending,removed,dismissed" doc:"pending includes the ones being checked"`
}

type removalRequestListOutput struct {
	Body struct {
		Items   []*removalRequestBody `json:"items"`
		Pending int64                 `json:"pending" doc:"How many requests wait for a decision"`
	}
}

type removalIDInput struct {
	ID string `path:"id"`
}

func removalError(err error, doing string) error {
	var refused *removal.RefusedError
	switch {
	case errors.As(err, &refused):
		return huma.Error422UnprocessableEntity(refused.Reason)
	case errors.Is(err, removal.ErrNotFound):
		return huma.Error404NotFound("not found")
	case errors.Is(err, removal.ErrNotPending), errors.Is(err, removal.ErrBusy), errors.Is(err, removal.ErrRestored):
		return huma.Error409Conflict(err.Error())
	default:
		return huma.NewError(http.StatusInternalServerError, "failed to "+doing, err)
	}
}

// RegisterRemovalRequestRoutes registers the endpoints for files marked
// for removal and the record of removed files. Marking a file removes
// nothing: POST .../remove does, after a person has looked at it, and
// then only into the recycle bin.
func RegisterRemovalRequestRoutes(api huma.API, svc *removal.Service) {
	huma.Register(api, huma.Operation{
		OperationID:   "create-removal-request",
		Method:        http.MethodPost,
		Path:          "/api/v1/removal-requests",
		Summary:       "Mark a file for removal",
		Description:   "Puts the file on the list a person reviews. Nothing is removed. Refused with 422 when Pilot does not track the file, it is not inside a library folder or is not the file described. Marking a file that already waits updates the waiting request with these details and returns it; 409 while it is being removed.",
		Tags:          []string{"Removal requests"},
		DefaultStatus: http.StatusCreated,
	}, func(ctx context.Context, in *removalRequestCreateInput) (*removalRequestOutput, error) {
		r, err := svc.Create(ctx, removal.NewRequest{
			Path: in.Body.Path, SizeBytes: in.Body.SizeBytes, ModifiedAtNs: in.Body.ModifiedAtNs,
			Reason: in.Body.Reason, Note: in.Body.Note, KeepPath: in.Body.KeepPath, AlsoPaths: in.Body.AlsoPaths, RequestedBy: in.Body.RequestedBy,
		})
		if err != nil {
			return nil, removalError(err, "mark the file")
		}
		logChange(ctx, "file marked for removal", "removal_id", r.ID, "path", in.Body.Path, "reason", in.Body.Reason, "requested_by", in.Body.RequestedBy)
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-removal-requests",
		Method:      http.MethodGet,
		Path:        "/api/v1/removal-requests",
		Summary:     "List files marked for removal",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalRequestListInput) (*removalRequestListOutput, error) {
		rows, err := svc.List(ctx, in.Status, 0)
		if err != nil {
			return nil, removalError(err, "list removal requests")
		}
		pending, err := svc.CountPending(ctx)
		if err != nil {
			return nil, removalError(err, "count removal requests")
		}
		out := &removalRequestListOutput{}
		out.Body.Items = make([]*removalRequestBody, 0, len(rows))
		for _, r := range rows {
			out.Body.Items = append(out.Body.Items, toRemovalRequestBody(r))
		}
		out.Body.Pending = pending
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-removal-request",
		Method:      http.MethodGet,
		Path:        "/api/v1/removal-requests/{id}",
		Summary:     "Get one removal request",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalIDInput) (*removalRequestOutput, error) {
		r, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "read the removal request")
		}
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "approve-removal-request",
		Method:        http.MethodPost,
		Path:          "/api/v1/removal-requests/{id}/remove",
		Summary:       "Move the file a request names to the recycle bin",
		Description:   "Checks the file again (inside a library folder, tracked, unchanged), then moves it to the recycle bin, then removes its also_paths (each checked again to be the same file), and drops Pilot's records of them; the episode stays monitored, keeps has_file while another file of it is left, and when this was its last file the episode is held: nothing automatic fetches it again until a person asks. Refused with 422, saying why, when no recycle bin folder is set or a check fails. Answers 202 with status checking: an identical copy is compared in full and the move runs after the response, and the request ends removed, or pending with last_error. 409 when it was decided or is being removed.",
		Tags:          []string{"Removal requests"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *removalIDInput) (*removalRequestOutput, error) {
		r, err := svc.Approve(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "remove the file")
		}
		logChange(ctx, "file removal approved", "removal_id", r.ID, "path", r.Path)
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "dismiss-removal-request",
		Method:      http.MethodPost,
		Path:        "/api/v1/removal-requests/{id}/dismiss",
		Summary:     "Close a removal request and keep the file",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalIDInput) (*removalRequestOutput, error) {
		if err := svc.Dismiss(ctx, in.ID); err != nil {
			return nil, removalError(err, "dismiss the request")
		}
		r, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "read the removal request")
		}
		logChange(ctx, "file removal dismissed", "removal_id", r.ID, "path", r.Path)
		return &removalRequestOutput{Body: toRemovalRequestBody(r)}, nil
	})

	registerRemovedFileRoutes(api, svc)
}

type removedFileReleaseBody struct {
	Link         string `json:"link" enum:"recorded,guessed" doc:"recorded: the file's import recorded this grab. guessed: the last finished grab of the episode, or of a season pack of its season, before the file was imported; the file may have come from elsewhere"`
	GrabID       string `json:"grab_id,omitempty"`
	Title        string `json:"title"`
	GUID         string `json:"guid,omitempty"`
	IndexerID    string `json:"indexer_id,omitempty"`
	Protocol     string `json:"protocol,omitempty"`
	Size         int64  `json:"size,omitempty" doc:"The release's size as the indexer listed it"`
	ClientItemID string `json:"client_item_id,omitempty" doc:"The download client's id for it: a torrent's info hash"`
	SeasonPack   bool   `json:"season_pack" doc:"The release held a whole season. Grab again never grabs it again for one episode: it searches for that episode alone"`
}

type removedFileBody struct {
	ID               string                  `json:"id"`
	RemovalRequestID string                  `json:"removal_request_id,omitempty"`
	Path             string                  `json:"path" doc:"Where the file was"`
	AlsoPaths        []string                `json:"also_paths" doc:"Other names of the file (hard links) removed with it; restoring makes them again as hard links where it can"`
	Warning          string                  `json:"warning,omitempty" doc:"What could not be done to the other names: on removal, or once restored, on restore"`
	SizeBytes        int64                   `json:"size_bytes"`
	SeriesID         string                  `json:"series_id,omitempty" doc:"Empty once the series is deleted from Pilot"`
	EpisodeID        string                  `json:"episode_id,omitempty" doc:"Empty once the episode is deleted from Pilot"`
	SeriesTitle      string                  `json:"series_title,omitempty"`
	SeasonNumber     int64                   `json:"season_number"`
	EpisodeNumber    int64                   `json:"episode_number"`
	EpisodeTitle     string                  `json:"episode_title,omitempty"`
	Quality          json.RawMessage         `json:"quality,omitempty" doc:"The file's quality as Pilot recorded it"`
	BinPath          string                  `json:"bin_path" doc:"Where it went in the recycle bin"`
	RemovedAt        time.Time               `json:"removed_at"`
	RequestedBy      string                  `json:"requested_by,omitempty"`
	Reason           string                  `json:"reason,omitempty"`
	Note             string                  `json:"note,omitempty"`
	State            string                  `json:"state" enum:"in_bin,restoring,restored,gone" doc:"gone: no longer in the recycle bin (cleaned up or emptied); it can only be downloaded again"`
	RestoredAt       *time.Time              `json:"restored_at,omitempty"`
	LastError        string                  `json:"last_error,omitempty" doc:"Why the last attempt to put it back failed"`
	Release          *removedFileReleaseBody `json:"release,omitempty" doc:"The release the file came from, when Pilot can tell"`
}

func toRemovedFileBody(f removal.RemovedFile) *removedFileBody {
	b := &removedFileBody{
		ID: f.ID, RemovalRequestID: f.RemovalRequestID, Path: f.Path, SizeBytes: f.SizeBytes, SeriesID: f.SeriesID,
		EpisodeID: f.EpisodeID, SeriesTitle: f.SeriesTitle, SeasonNumber: f.SeasonNumber, EpisodeNumber: f.EpisodeNumber,
		EpisodeTitle: f.EpisodeTitle, BinPath: f.BinPath,
		RemovedAt: f.RemovedAt, RequestedBy: f.RequestedBy, Reason: f.Reason, Note: f.Note, State: f.State,
		RestoredAt: f.RestoredAt, LastError: f.LastError, AlsoPaths: nonNil(f.AlsoPaths), Warning: f.Warning,
	}
	if json.Valid([]byte(f.QualityJSON)) {
		b.Quality = json.RawMessage(f.QualityJSON)
	}
	if f.Release.Link != "" {
		r := f.Release
		b.Release = &removedFileReleaseBody{
			Link: r.Link, GrabID: r.GrabID, Title: r.Title, GUID: r.GUID, IndexerID: r.IndexerID,
			Protocol: r.Protocol, Size: r.Size, ClientItemID: r.ClientItemID, SeasonPack: r.SeasonPack,
		}
	}
	return b
}

type removedFileOutput struct {
	Body *removedFileBody
}

type removedFileListOutput struct {
	Body struct {
		Items []*removedFileBody `json:"items"`
	}
}

func registerRemovedFileRoutes(api huma.API, svc *removal.Service) {
	huma.Register(api, huma.Operation{
		OperationID: "list-removed-files",
		Method:      http.MethodGet,
		Path:        "/api/v1/removed-files",
		Summary:     "List files removed through removal requests",
		Description: "Newest first. Each says where the file was, where it went in the recycle bin, and the release it came from when Pilot can tell.",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, _ *struct{}) (*removedFileListOutput, error) {
		rows, err := svc.ListRemoved(ctx, 0)
		if err != nil {
			return nil, removalError(err, "list removed files")
		}
		out := &removedFileListOutput{}
		out.Body.Items = make([]*removedFileBody, 0, len(rows))
		for _, f := range rows {
			out.Body.Items = append(out.Body.Items, toRemovedFileBody(f))
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-removed-file",
		Method:      http.MethodGet,
		Path:        "/api/v1/removed-files/{id}",
		Summary:     "Get one removed file",
		Tags:        []string{"Removal requests"},
	}, func(ctx context.Context, in *removalIDInput) (*removedFileOutput, error) {
		f, err := svc.GetRemoved(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "read the removed file")
		}
		return &removedFileOutput{Body: toRemovedFileBody(f)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "restore-removed-file",
		Method:        http.MethodPost,
		Path:          "/api/v1/removed-files/{id}/restore",
		Summary:       "Put a removed file back from the recycle bin",
		Description:   "Moves the file back to where it was, makes Pilot's record of it again, marks the episode as having a file and ends its hold; then makes its also_paths again as hard links, reporting in warning any it could not. Never overwrites: refused with 422 when something is already there, the file is no longer in the bin, or the episode is gone from Pilot. Answers 202 with state restoring; the move runs after the response and ends restored, or in_bin with last_error.",
		Tags:          []string{"Removal requests"},
		DefaultStatus: http.StatusAccepted,
	}, func(ctx context.Context, in *removalIDInput) (*removedFileOutput, error) {
		f, err := svc.Restore(ctx, in.ID)
		if err != nil {
			return nil, removalError(err, "put the file back")
		}
		return &removedFileOutput{Body: toRemovedFileBody(f)}, nil
	})
}
