package removal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Other names must be the same file (one inode) inside a library, and
// are checked when the request is made.
func TestCreate_AlsoPathsMustBeTheSameFile(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "Show (2022)", "Season 01", "Show - S01E01.mkv"), "12345")
	link := filepath.Join(e.lib, "Show dup", "Show - S01E01.mkv")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	copyOf := e.write(filepath.Join(e.lib, "Copy", "Show - S01E01.mkv"), "12345") // same bytes, another file
	outside := filepath.Join(e.outside, "Show - S01E01.mkv")
	if err := os.Link(path, outside); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(e.lib, "sym.mkv")
	if err := os.Symlink(path, sym); err != nil {
		t.Fatal(err)
	}
	many := make([]string, MaxAlsoPaths+1)
	for i := range many {
		many[i] = link
	}

	for name, tc := range map[string]struct {
		also []string
		want string
	}{
		"another file with the same bytes": {[]string{copyOf}, copyOf + " is not another name of the same file"},
		"a name outside the libraries":     {[]string{outside}, outside + " cannot be removed"},
		"a symlink to the file":            {[]string{sym}, sym + " cannot be removed"},
		"the file itself":                  {[]string{path}, "is the file itself"},
		"a name twice":                     {[]string{link, link}, "named twice"},
		"too many":                         {many, "at most"},
	} {
		_, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, AlsoPaths: tc.also})
		if got := refused(err); !strings.Contains(got, tc.want) {
			t.Errorf("%s: refusal = %q (%v); want it to say %q", name, got, err, tc.want)
		}
	}

	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, AlsoPaths: []string{link}})
	if err != nil {
		t.Fatal(err)
	}
	// Three names: this one, the other library name, and the one outside.
	if r.LinkCount != 3 || r.NamesElsewhere != 1 || len(r.AlsoPaths) != 1 || r.AlsoPaths[0] != link {
		t.Errorf("request = links %d, elsewhere %d, also %v; want 3, 1, [%s]", r.LinkCount, r.NamesElsewhere, r.AlsoPaths, link)
	}

	// Marking again replaces them.
	again, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5})
	if err != nil || again.ID != r.ID || len(again.AlsoPaths) != 0 || again.NamesElsewhere != 2 {
		t.Errorf("marked again = %+v, %v; want the same request with no other names", again, err)
	}
}

// On approval the file goes to the bin, then its other names, with any
// record of them; the record of what was removed lists them, and restore
// makes them again as hard links.
func TestApprove_RemovesOtherNamesAndRestoreRelinksThem(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "Show (2022)", "Season 01", "Show - S01E01.mkv"), "12345")
	tracked := filepath.Join(e.lib, "Show (2022)", "Season 01", "Show - S01E01 copy.mkv")
	plain := filepath.Join(e.lib, "Other", "Show - S01E01.mkv")
	for _, p := range []string{tracked, plain} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(path, p); err != nil {
			t.Fatal(err)
		}
	}
	e.track(tracked, nil)

	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, AlsoPaths: []string{tracked, plain}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.approve(r.ID)
	if err != nil || got.Status != StatusRemoved {
		t.Fatalf("approve = %+v, %v", got, err)
	}
	for _, p := range []string{path, tracked, plain} {
		if exists(p) {
			t.Errorf("%s still there after approval", p)
		}
	}
	rf, _ := e.svc.GetRemoved(ctx, got.RemovedFileID)
	if b, _ := os.ReadFile(rf.BinPath); string(b) != "12345" { //nolint:gosec // test file
		t.Fatalf("bin holds %q", b)
	}
	if len(rf.AlsoPaths) != 2 || rf.Warning != "" {
		t.Errorf("removed file lists %v, warning %q", rf.AlsoPaths, rf.Warning)
	}
	if files := e.filesOf(); len(files) != 0 {
		t.Errorf("%d records left; the tracked other name's record must go too", len(files))
	}
	if !e.held() {
		t.Error("episode not held after all its names were removed")
	}

	// One name cannot be made again: something is in its place.
	e.write(plain, "in the way")
	back, err := e.restore(rf.ID)
	if err != nil || back.State != StateRestored {
		t.Fatalf("restore = %+v, %v", back, err)
	}
	pi, _ := os.Stat(path)
	ti, err := os.Stat(tracked)
	if err != nil || !os.SameFile(pi, ti) {
		t.Errorf("%s not made again as a hard link of the file: %v", tracked, err)
	}
	if !strings.Contains(back.Warning, plain) {
		t.Errorf("warning = %q; want it to name %s", back.Warning, plain)
	}
	if b, _ := os.ReadFile(plain); string(b) != "in the way" { //nolint:gosec // test file
		t.Error("the file in the way was replaced")
	}
}

// failingBin refuses every move, after checking the other names are
// still there when it is asked.
type failingBin struct {
	Bin
	t     *testing.T
	names []string
}

func (b failingBin) Recycle(context.Context, string, string) (string, error) {
	for _, n := range b.names {
		if !exists(n) {
			b.t.Errorf("%s was removed before the file was in the bin", n)
		}
	}
	return "", os.ErrPermission
}

// When the file cannot go to the bin, its other names stay.
func TestApprove_OtherNamesStayWhenTheMoveFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	other := filepath.Join(e.lib, "b.mkv")
	if err := os.Link(path, other); err != nil {
		t.Fatal(err)
	}
	e.svc.bin = failingBin{Bin: e.svc.bin, t: t, names: []string{path, other}}
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, AlsoPaths: []string{other}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := e.approve(r.ID)
	if got.Status != StatusPending || got.LastError == "" {
		t.Errorf("request = %+v; want pending with why", got)
	}
	if !exists(path) || !exists(other) {
		t.Error("a name was removed although the move failed")
	}
}

// An other name replaced by another file between marking and approval
// is refused, naming it.
func TestApprove_ChecksOtherNamesAgain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	path := e.writeTracked(filepath.Join(e.lib, "a.mkv"), "12345")
	other := filepath.Join(e.lib, "b.mkv")
	if err := os.Link(path, other); err != nil {
		t.Fatal(err)
	}
	r, err := e.svc.Create(ctx, NewRequest{Path: path, SizeBytes: 5, AlsoPaths: []string{other}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	e.write(other, "12345")
	if _, err := e.approve(r.ID); !strings.Contains(refused(err), other) {
		t.Errorf("approve: %v; want refused naming %s", err, other)
	}
	if !exists(path) {
		t.Error("file removed although its other name was refused")
	}
}
