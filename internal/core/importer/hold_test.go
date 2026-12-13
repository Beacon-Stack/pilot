package importer

import (
	"context"
	"testing"
)

// An import records the grab the file came from, so a removed file can
// be tied to its release, and ends the hold of an episode held after its
// file was removed: a file for it has arrived.
func TestImport_RecordsGrabAndEndsHold(t *testing.T) {
	f := newRetryFixture(t)
	f.exec(`UPDATE episodes SET held_since = ? WHERE id = 'ep-1'`, fixtureNow)

	if err := f.importLikeSubscribe(f.packDir); err != nil {
		t.Fatal(err)
	}
	ep, err := f.q.GetEpisode(context.Background(), "ep-1")
	if err != nil {
		t.Fatal(err)
	}
	if ep.HeldSince != nil {
		t.Error("episode still held after a file for it was imported")
	}
	files, err := f.q.ListEpisodeFilesByEpisodeID(context.Background(), "ep-1")
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %v, %v", files, err)
	}
	if files[0].GrabID == nil || *files[0].GrabID != f.grabID {
		t.Errorf("grab_id = %v; want %q recorded on import", files[0].GrabID, f.grabID)
	}

}
