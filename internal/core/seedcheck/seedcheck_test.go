package seedcheck

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beacon-stack/pilot/plugins/downloaders/haul"
)

const (
	hashA = "e153b91ee97f0908aee5fd6b9ac1b77340543365"
	hashB = "d12eb0f8a38d4655935b3acde812fc19faa0d132"
)

type fakeHaul struct {
	got     []haul.SwarmTarget
	reports []haul.SwarmReport
	err     error
}

func (f *fakeHaul) CheckSwarms(_ context.Context, targets []haul.SwarmTarget) ([]haul.SwarmReport, error) {
	f.got = targets
	return f.reports, f.err
}

func serviceWith(f *fakeHaul) *Service {
	return &Service{find: func(context.Context) (swarmChecker, error) { return f, nil }}
}

func TestCheck(t *testing.T) {
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	f := &fakeHaul{reports: []haul.SwarmReport{
		{InfoHash: hashA, Seeders: 39, Leechers: 9, Known: true, CheckedAt: at},
		{InfoHash: hashB, Known: false},
	}}
	magnetA := "magnet:?xt=urn:btih:E153B91EE97F0908AEE5FD6B9AC1B77340543365&dn=x" +
		"&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337%2Fannounce&tr=udp%3A%2F%2Fopen.demonii.com%3A1337%2Fannounce"

	got, err := serviceWith(f).Check(context.Background(), []Candidate{
		{GUID: "a1", DownloadURL: magnetA},
		{GUID: "a2", InfoHash: hashA, DownloadURL: "http://pulse/dl/1"}, // same torrent, another indexer
		{GUID: "b", InfoHash: hashB},
		{GUID: "no-hash", DownloadURL: "http://pulse/dl/2"},
	})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}

	if len(f.got) != 2 {
		t.Fatalf("Haul was asked about %d torrents, want 2 (one per info hash)", len(f.got))
	}
	if f.got[0].InfoHash != hashA || len(f.got[0].Trackers) != 2 {
		t.Fatalf("first target = %+v, want the lowercased hash and both magnet trackers", f.got[0])
	}

	want := Verdict{Seeders: 39, Leechers: 9, CheckedAt: at}
	if got["a1"] != want || got["a2"] != want {
		t.Fatalf("both copies of the torrent should get the verdict, got %+v", got)
	}
	if _, ok := got["b"]; ok {
		t.Fatal("a torrent no tracker answered about must be left out, not reported as zero")
	}
	if _, ok := got["no-hash"]; ok {
		t.Fatal("a release with no info hash can't be checked")
	}
}

func TestCheckWithNothingCheckableSkipsHaul(t *testing.T) {
	s := &Service{find: func(context.Context) (swarmChecker, error) {
		t.Fatal("Haul should not be looked up when no candidate has an info hash")
		return nil, nil
	}}
	got, err := s.Check(context.Background(), []Candidate{{GUID: "x", DownloadURL: "http://pulse/dl/9"}})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want empty, nil", got, err)
	}
}

func TestCheckUnavailable(t *testing.T) {
	old := serviceWith(&fakeHaul{err: haul.ErrSwarmCheckUnsupported})
	if _, err := old.Check(context.Background(), []Candidate{{GUID: "a", InfoHash: hashA}}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an old Haul should give ErrUnavailable, got %v", err)
	}
	none := &Service{find: func(context.Context) (swarmChecker, error) { return nil, ErrUnavailable }}
	if _, err := none.Check(context.Background(), []Candidate{{GUID: "a", InfoHash: hashA}}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no Haul client should give ErrUnavailable, got %v", err)
	}
}

func TestCheckCapsTargets(t *testing.T) {
	f := &fakeHaul{}
	var cands []Candidate
	for i := 0; i < 70; i++ {
		h := []byte(hashA)
		h[38] = "0123456789"[i/10]
		h[39] = "0123456789"[i%10]
		cands = append(cands, Candidate{GUID: string(h), InfoHash: string(h)})
	}
	if _, err := serviceWith(f).Check(context.Background(), cands); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(f.got) != maxCandidates {
		t.Fatalf("asked about %d torrents, want the cap of %d", len(f.got), maxCandidates)
	}
}

func TestCheckable(t *testing.T) {
	if !(Candidate{InfoHash: hashA}).Checkable() || !(Candidate{DownloadURL: "magnet:?xt=urn:btih:" + hashA}).Checkable() {
		t.Fatal("a candidate with an info hash or a magnet link is checkable")
	}
	if (Candidate{DownloadURL: "http://pulse/dl/1"}).Checkable() {
		t.Fatal("a candidate behind a plain URL is not checkable")
	}
}

func TestNormalizeHash(t *testing.T) {
	cases := map[string]string{
		hashA: hashA,
		"E153B91EE97F0908AEE5FD6B9AC1B77340543365": hashA,
		"4FJ3SHXJP4EQRLXF7VVZVQNXONAFIM3F":         hashA, // base32 of the same 20 bytes
		"":                                         "",
		"nothex":                                   "",
		"zz53b91ee97f0908aee5fd6b9ac1b77340543365": "",
	}
	for in, want := range cases {
		if got := normalizeHash(in); got != want {
			t.Errorf("normalizeHash(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseMagnetIgnoresOtherURLs(t *testing.T) {
	if h, _ := parseMagnet("http://pulse/dl?xt=urn:btih:" + hashA); h != "" {
		t.Fatalf("a non-magnet URL gave hash %q", h)
	}
	if h, _ := parseMagnet("magnet:?xt=urn:btmh:1220abcd"); h != "" {
		t.Fatalf("a v2-only magnet gave hash %q", h)
	}
}
