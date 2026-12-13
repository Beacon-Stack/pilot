package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Marking a file removes nothing; removing it is a second, separate call
// that moves it to the recycle bin. An untracked file or one outside
// every library is refused, and with no recycle bin nothing is removed.
// The episode is then held until a person asks for it.
func TestRemovalRequestsAPI(t *testing.T) {
	e := newTestEnv(t, routerTestKey)
	auth := map[string]string{"X-Api-Key": routerTestKey, "Content-Type": "application/json"}
	call := func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		raw := ""
		if body != nil {
			b, _ := json.Marshal(body)
			raw = string(b)
		}
		resp, out := e.do(t, method, path, auth, raw)
		var m map[string]any
		_ = json.Unmarshal([]byte(out), &m)
		return resp.StatusCode, m
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	libDir, binDir := filepath.Join(base, "tv"), filepath.Join(base, "recycle")
	inside := filepath.Join(libDir, "Show (2022)", "Season 01", "Show - S01E01.mkv")
	untracked := filepath.Join(libDir, "Other.mkv")
	outside := filepath.Join(base, "notes.txt")
	for _, p := range []string{inside, untracked, outside} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("12345"), 0o644); err != nil { //nolint:gosec // a stand-in for a media file
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO quality_profiles (id, name, created_at, updated_at) VALUES ('qp', 'Any', ?, ?)`, []any{now, now}},
		{`INSERT INTO libraries (id, name, root_path, default_quality_profile_id, created_at, updated_at) VALUES ('lib', 'TV', ?, 'qp', ?, ?)`, []any{libDir, now, now}},
		{`INSERT INTO series (id, tmdb_id, title, sort_title, year, library_id, quality_profile_id, added_at, updated_at) VALUES ('s1', 1, 'Show', 'show', 2022, 'lib', 'qp', ?, ?)`, []any{now, now}},
		{`INSERT INTO seasons (id, series_id, season_number) VALUES ('season1', 's1', 1)`, nil},
		{`INSERT INTO episodes (id, series_id, season_id, season_number, episode_number, title, air_date, monitored, has_file) VALUES ('e1', 's1', 'season1', 1, 1, 'Pilot', '2022-01-01', TRUE, TRUE)`, nil},
		{`INSERT INTO episode_files (id, episode_id, series_id, path, size_bytes, quality_json, imported_at, indexed_at) VALUES ('ef1', 'e1', 's1', ?, 5, '{}', ?, ?)`, []any{inside, now, now}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}

	for name, body := range map[string]map[string]any{
		"outside the library": {"path": outside, "size_bytes": 5},
		"not tracked":         {"path": untracked, "size_bytes": 5},
	} {
		code, out := call("POST", "/api/v1/removal-requests", body)
		if code != http.StatusUnprocessableEntity {
			t.Errorf("marking a file %s = %d; want 422; body: %v", name, code, out)
		}
		if name == "not tracked" && !strings.Contains(out["detail"].(string), "Pilot does not track this file, so it does not remove it") {
			t.Errorf("refusal = %v", out["detail"])
		}
	}

	code, made := call("POST", "/api/v1/removal-requests", map[string]any{
		"path": inside, "size_bytes": 5, "reason": "duplicate_title", "requested_by": "atlas",
	})
	if code != http.StatusCreated {
		t.Fatalf("marking a file = %d; body: %v", code, made)
	}
	id, _ := made["id"].(string)
	if made["link_count"] != float64(1) || made["status"] != "pending" || made["episode_id"] != "e1" ||
		made["series_title"] != "Show" || made["only_file"] != true {
		t.Errorf("request = %v", made)
	}
	if also, ok := made["also_paths"].([]any); !ok || len(also) != 0 {
		t.Errorf("also_paths = %v; want []", made["also_paths"])
	}
	if _, ok := made["names_elsewhere"]; ok {
		t.Errorf("names_elsewhere = %v on a file with one name; want it left out", made["names_elsewhere"])
	}
	// Marking it again replaces the waiting request.
	code, again := call("POST", "/api/v1/removal-requests", map[string]any{"path": inside, "size_bytes": 5, "note": "again", "requested_by": "atlas"})
	if code != http.StatusCreated || again["id"] != id || again["note"] != "again" {
		t.Errorf("marking again = %d %v; want the same request with the new note", code, again)
	}
	if code, list := call("GET", "/api/v1/removal-requests", nil); code != http.StatusOK || list["pending"] != float64(1) {
		t.Errorf("list = %d %v", code, list)
	}

	// No recycle bin yet: refused, nothing removed.
	code, out := call("POST", "/api/v1/removal-requests/"+id+"/remove", nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(out["detail"].(string), "Settings > Media Management") {
		t.Fatalf("removing with no recycle bin = %d %v; want 422 pointing at the setting", code, out)
	}
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("the file was removed with no recycle bin: %v", err)
	}

	_, mm := call("GET", "/api/v1/media-management", nil)
	mm["recycle_bin_path"] = binDir
	if code, out := call("PUT", "/api/v1/media-management", mm); code != http.StatusOK {
		t.Fatalf("setting the recycle bin = %d %v", code, out)
	}

	if code, out := call("POST", "/api/v1/removal-requests/"+id+"/remove", nil); code != http.StatusAccepted {
		t.Fatalf("removing = %d %v", code, out)
	}
	var got map[string]any
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, got = call("GET", "/api/v1/removal-requests/"+id, nil)
		if got["status"] != "checking" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got["status"] != "removed" {
		t.Fatalf("request = %v; want removed", got)
	}
	binPath := filepath.Join(binDir, "Show (2022)", "Season 01", "Show - S01E01.mkv")
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("the file is not in the recycle bin: %v", err)
	}
	if code, _ := call("POST", "/api/v1/removal-requests/"+id+"/remove", nil); code != http.StatusConflict {
		t.Errorf("removing twice = %d; want 409", code)
	}

	resp, raw := e.do(t, "GET", "/api/v1/removed-files", auth, "")
	var removed struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal([]byte(raw), &removed)
	if resp.StatusCode != http.StatusOK || len(removed.Items) != 1 || removed.Items[0]["id"] != got["removed_file_id"] ||
		removed.Items[0]["state"] != "in_bin" || removed.Items[0]["bin_path"] != binPath || removed.Items[0]["episode_id"] != "e1" {
		t.Fatalf("removed files = %s", raw)
	}
	rfID, _ := removed.Items[0]["id"].(string)

	// Its last file is gone: the episode is held, still monitored.
	episode := func() map[string]any {
		_, ep := call("GET", "/api/v1/episodes/e1", nil)
		return ep
	}
	if ep := episode(); ep["held_since"] == nil || ep["monitored"] != true || ep["has_file"] != false {
		t.Fatalf("episode = %v; want held, monitored, no file", ep)
	}
	// Grabbing the removed file again is a person asking for it, which
	// ends the hold whatever the search finds (there are no indexers).
	if code, out := call("POST", "/api/v1/removed-files/"+rfID+"/grab", nil); code != http.StatusOK || out["same_release"] != false {
		t.Errorf("grab again = %d %v", code, out)
	}
	if ep := episode(); ep["held_since"] != nil {
		t.Error("episode still held after its removed file was grabbed again")
	}

	if code, out := call("POST", "/api/v1/removed-files/"+rfID+"/restore", nil); code != http.StatusAccepted {
		t.Fatalf("restore = %d %v", code, out)
	}
	var rf map[string]any
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, rf = call("GET", "/api/v1/removed-files/"+rfID, nil)
		if rf["state"] != "restoring" || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rf["state"] != "restored" {
		t.Fatalf("removed file = %v; want restored", rf)
	}
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("the file is not back: %v", err)
	}
	if ep := episode(); ep["has_file"] != true {
		t.Errorf("episode after restore = %v; want has_file", ep)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("the file outside the library was touched: %v", err)
	}

	// The episode page's "Fetch it again" ends a hold.
	if code, _ := call("DELETE", "/api/v1/episodes/e1/hold", nil); code != http.StatusOK {
		t.Errorf("end hold = %d", code)
	}
	if code, _ := call("DELETE", "/api/v1/episodes/nope/hold", nil); code != http.StatusNotFound {
		t.Errorf("end hold of an unknown episode = %d; want 404", code)
	}
}
