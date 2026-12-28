package app

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/liblaf/swarmfolio/internal/config"
	"github.com/liblaf/swarmfolio/internal/mteam"
	"github.com/liblaf/swarmfolio/internal/qbittorrent"
	"github.com/liblaf/swarmfolio/internal/strategy"
)

const (
	GiB = 1 << 30
	TiB = 1 << 40
)

type fakeQB struct {
	torrents       []qbittorrent.Torrent
	freeSpace      int64
	preallocateAll bool
	deleted        [][]string
	added          []string
	addedMeta      [][]byte
	parsed         int
	files          [][]string
}

func (f *fakeQB) Torrents(context.Context, bool) ([]qbittorrent.Torrent, error) {
	return f.torrents, nil
}
func (f *fakeQB) Storage(context.Context, string, string) (qbittorrent.Storage, error) {
	return qbittorrent.Storage{SavePath: "/data", PreallocateAll: f.preallocateAll}, nil
}
func (f *fakeQB) FreeSpace(context.Context) (int64, error) { return f.freeSpace, nil }
func (f *fakeQB) ParseMetadata(context.Context, []byte) ([]string, error) {
	f.parsed++
	if f.files != nil {
		return f.files[f.parsed-1], nil
	}
	return []string{"file"}, nil
}
func (f *fakeQB) Add(_ context.Context, req qbittorrent.AddRequest) error {
	f.added = append(f.added, req.MetainfoName)
	f.addedMeta = append(f.addedMeta, slices.Clone(req.Metainfo))
	return nil
}
func (f *fakeQB) Delete(_ context.Context, hashes []string, deleteFiles bool) error {
	if !deleteFiles {
		return errors.New("expected deleteFiles=true")
	}
	f.deleted = append(f.deleted, slices.Clone(hashes))
	return nil
}

type fakeMTeam struct {
	candidates    []mteam.Torrent
	incomplete    []mteam.Torrent
	searchHits    int
	incompleteHit int
	downloadErr   map[int64]error
	downloadMeta  map[int64][]byte
	downloads     []int64
}

func (f *fakeMTeam) Search(context.Context) ([]mteam.Torrent, error) {
	f.searchHits++
	return f.candidates, nil
}
func (f *fakeMTeam) Incomplete(context.Context) ([]mteam.Torrent, error) {
	f.incompleteHit++
	return f.incomplete, nil
}
func (f *fakeMTeam) Download(_ context.Context, id int64) ([]byte, error) {
	f.downloads = append(f.downloads, id)
	if err := f.downloadErr[id]; err != nil {
		return nil, err
	}
	if data, ok := f.downloadMeta[id]; ok {
		return data, nil
	}
	return []byte("d7:comment14:TorrenTGui.ORG4:infod6:lengthi1e4:name1:xee"), nil
}

func testSettings(t *testing.T) config.Settings {
	t.Helper()
	s, err := config.Parse([]byte("[mteam]\napi-key = \"test\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPlanIsReadOnlyAndSkipsDownloadQuota(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	qb := &fakeQB{
		freeSpace: 2 * TiB,
		torrents: []qbittorrent.Torrent{
			{Hash: "broken", Name: "broken", SavePath: "/data", Files: []string{"broken"}, Category: "swarmfolio", Progress: 1, Size: 10 * GiB, Popularity: 0.5, State: "error", AddedOn: now.Add(-8 * 24 * time.Hour), LastActivity: now.Add(-8 * 24 * time.Hour)},
			{Hash: "idle-seed", Name: "idle-seed", Category: "swarmfolio", Progress: 1, Size: 10 * GiB, Popularity: 0.5, State: "stalledUP", AddedOn: now.Add(-30 * 24 * time.Hour), LastActivity: now.Add(-30 * 24 * time.Hour)},
		},
	}
	mt := &fakeMTeam{
		candidates: []mteam.Torrent{
			{ID: 101, Name: "hot", Size: 20 * GiB, Seeders: 2, Leechers: 10, Free: true, UploadMultiplier: 2},
		},
	}

	report, err := Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}.Execute(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(qb.deleted) != 0 || len(qb.added) != 0 || qb.parsed != 0 || len(mt.downloads) != 0 || mt.incompleteHit != 0 {
		t.Fatalf("plan mutated or called unexpected APIs: deleted=%v added=%v downloads=%v incomplete=%d", qb.deleted, qb.added, mt.downloads, mt.incompleteHit)
	}
	if len(report.Cleanups) != 1 || len(report.Additions) != 1 || report.Additions[0].Applied {
		t.Fatalf("report = %#v", report)
	}
}

func TestApplyExecutesCleanupAndSkipsDailyLimitWithoutEvictingSeeds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	qb := &fakeQB{
		freeSpace: 1*TiB + 17*GiB, // -7 GiB outstanding = 1 TiB + 10 GiB; +10 GiB cleanup = 1 TiB + 20 GiB projected.
		torrents: []qbittorrent.Torrent{
			// Incomplete torrent that is no longer free -> Stage 1 cleanup (+10 GiB).
			{Hash: "expired", Name: "expired", SavePath: "/data", Files: []string{"expired"}, Category: "swarmfolio", Progress: 0.3, Size: 10 * GiB, AmountLeft: 7 * GiB, Availability: 2, State: "downloading", Comment: "50", AddedOn: now.Add(-10 * time.Minute), LastActivity: now},
			// Healthy 7d+ seeds must never be evicted to make room for additions.
			{Hash: "seed1", Name: "seed1", SavePath: "/data", Files: []string{"seed1"}, Category: "swarmfolio", Progress: 1, Size: 20 * GiB, Popularity: 1.5, SeedingTime: 9 * 24 * time.Hour, AddedOn: now.Add(-9 * 24 * time.Hour), LastActivity: now},
			{Hash: "seed2", Name: "seed2", SavePath: "/data", Files: []string{"seed2"}, Category: "swarmfolio", Progress: 1, Size: 20 * GiB, Popularity: 2.5, SeedingTime: 9 * 24 * time.Hour, AddedOn: now.Add(-9 * 24 * time.Hour), LastActivity: now},
		},
	}
	mt := &fakeMTeam{
		incomplete: []mteam.Torrent{
			{ID: 50, Name: "expired", Size: 10 * GiB, Free: false},
		},
		candidates: []mteam.Torrent{
			{ID: 200, Name: "limited", Size: 20 * GiB, Seeders: 1, Leechers: 20, Free: true, UploadMultiplier: 2},
			{ID: 201, Name: "ok", Size: 20 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
			{ID: 202, Name: "no-room", Size: 10 * GiB, Seeders: 1, Leechers: 5, Free: true, UploadMultiplier: 1},
		},
		downloadErr: map[int64]error{
			200: mteam.ErrTorrentDownloadLimit,
		},
	}

	report, err := Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}.Execute(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	// Candidate 200 hit daily download limit; candidate 201 consumed the 20 GiB spare space;
	// candidate 202 did not fit and must NOT evict seed1 or seed2.
	if len(report.SkippedCandidates) != 1 || report.SkippedCandidates[0].CandidateID != 200 {
		t.Fatalf("SkippedCandidates = %#v", report.SkippedCandidates)
	}
	if len(qb.added) != 1 || qb.added[0] != "201.torrent" {
		t.Fatalf("added = %v, want [201.torrent]", qb.added)
	}
	if !bytes.Contains(qb.addedMeta[0], []byte("7:comment3:201")) {
		t.Fatalf("added metainfo missing stamped M-Team ID comment: %q", qb.addedMeta[0])
	}
	if len(qb.deleted) != 1 || !slices.Equal(qb.deleted[0], []string{"expired"}) {
		t.Fatalf("deleted = %v, want [[expired]]", qb.deleted)
	}
	if !report.Cleanups[0].Applied || len(report.Additions) != 1 || !report.Additions[0].Applied || report.Additions[0].CandidateID != 201 {
		t.Fatalf("report = %#v", report)
	}
}

func TestSkipsMTeamSearchWhenSlotsOrDiskFull(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	t.Run("max-downloading slots full", func(t *testing.T) {
		qb := &fakeQB{
			freeSpace:      2 * TiB,
			preallocateAll: true,
			torrents: []qbittorrent.Torrent{
				{Hash: "d1", Category: "swarmfolio", Progress: 0.2, Size: 10 * GiB, Availability: 2, State: "downloading", Comment: "1", AddedOn: now.Add(-10 * time.Minute), LastActivity: now},
				{Hash: "d2", Category: "swarmfolio", Progress: 0.3, Size: 10 * GiB, Availability: 2, State: "downloading", Comment: "2", AddedOn: now.Add(-10 * time.Minute), LastActivity: now},
				{Hash: "d3", Category: "swarmfolio", Progress: 0.4, Size: 10 * GiB, Availability: 2, State: "downloading", Comment: "3", AddedOn: now.Add(-10 * time.Minute), LastActivity: now},
			},
		}
		mt := &fakeMTeam{
			incomplete: []mteam.Torrent{{ID: 1, Free: true}, {ID: 2, Free: true}, {ID: 3, Free: true}},
		}
		if _, err := (Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}).Execute(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		if mt.searchHits != 0 {
			t.Fatalf("searchHits = %d, want 0 when max-downloading is full", mt.searchHits)
		}
	})

	t.Run("insufficient spare space for min-size", func(t *testing.T) {
		qb := &fakeQB{freeSpace: 1*TiB + 500<<20, preallocateAll: true}
		mt := &fakeMTeam{}
		if _, err := (Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}).Execute(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		if mt.searchHits != 0 {
			t.Fatalf("searchHits = %d, want 0 when spare space < min-size", mt.searchHits)
		}
	})
}

func TestSkipsDuplicateInfoHashAndAbnormalOnlyIncompleteCall(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	dupInfo := []byte("d6:lengthi1e4:name3:dupe")
	dupHash := sha1.Sum(dupInfo)
	dupMeta := append(append([]byte("d4:info"), dupInfo...), 'e')
	freshMeta := []byte("d4:infod6:lengthi2e4:name5:freshee")

	qb := &fakeQB{
		freeSpace:      1*TiB + 15*GiB,
		preallocateAll: true,
		torrents: []qbittorrent.Torrent{
			// Manual torrent in another category with no M-Team comment: matches by info_hash!
			{Hash: hex.EncodeToString(dupHash[:]), Name: "manual", SavePath: "/data", Files: []string{"manual"}, Category: "movies", Progress: 1, Size: 10 * GiB, AddedOn: now.Add(-time.Hour), LastActivity: now},
			// Incomplete managed torrent in hard error state: must NOT trigger MTeam.Incomplete().
			{Hash: "broken", Name: "broken", SavePath: "/data", Files: []string{"broken"}, Category: "swarmfolio", Progress: 0.2, Size: 5 * GiB, State: "error", AddedOn: now.Add(-time.Minute), LastActivity: now},
		},
	}
	mt := &fakeMTeam{
		candidates: []mteam.Torrent{
			{ID: 300, Name: "dup-by-hash", Size: 10 * GiB, Seeders: 1, Leechers: 30, Free: true, UploadMultiplier: 2},
			{ID: 301, Name: "fresh", Size: 10 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
		},
		downloadMeta: map[int64][]byte{
			300: dupMeta,
			301: freshMeta,
		},
	}

	report, err := Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}.Execute(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if mt.incompleteHit != 0 {
		t.Fatalf("incompleteHit = %d, want 0 when only incomplete torrent is abnormal", mt.incompleteHit)
	}
	if len(report.SkippedCandidates) != 1 || report.SkippedCandidates[0].CandidateID != 300 {
		t.Fatalf("SkippedCandidates = %#v, want [300]", report.SkippedCandidates)
	}
	if qb.parsed != 1 {
		t.Fatalf("parse count = %d, want 1", qb.parsed)
	}
	if len(qb.added) != 1 || qb.added[0] != "301.torrent" {
		t.Fatalf("added = %v, want [301.torrent]", qb.added)
	}
	if report.ProjectedAvailableBytes != 1*TiB+10*GiB {
		t.Fatalf("ProjectedAvailableBytes = %d, want %d", report.ProjectedAvailableBytes, 1*TiB+10*GiB)
	}
}

func TestDownloadRefusedBudgetCapsAtThree(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	qb := &fakeQB{freeSpace: 2 * TiB, preallocateAll: true}
	mt := &fakeMTeam{
		candidates: []mteam.Torrent{
			{ID: 1, Name: "r1", Size: 2 * GiB, Seeders: 1, Leechers: 40, Free: true, UploadMultiplier: 1},
			{ID: 2, Name: "r2", Size: 2 * GiB, Seeders: 1, Leechers: 30, Free: true, UploadMultiplier: 1},
			{ID: 3, Name: "r3", Size: 2 * GiB, Seeders: 1, Leechers: 20, Free: true, UploadMultiplier: 1},
			{ID: 4, Name: "r4", Size: 2 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
		},
		downloadErr: map[int64]error{
			1: &mteam.DownloadRefusedError{Code: 101},
			2: &mteam.DownloadRefusedError{Code: 102},
			3: &mteam.DownloadRefusedError{Code: 103},
			4: &mteam.DownloadRefusedError{Code: 104},
		},
	}

	report, err := Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}.Execute(context.Background(), true)
	if err == nil {
		t.Fatal("expected 4th DownloadRefusedError to fail Execute")
	}
	if len(report.SkippedCandidates) != 3 || report.Error == "" {
		t.Fatalf("report = %#v", report)
	}
}

func TestApplySkipsFileConflictsOnlyOnAdd(t *testing.T) {
	t.Parallel()
	qb := &fakeQB{
		freeSpace: 2 * TiB,
		torrents: []qbittorrent.Torrent{
			{Hash: "old", Category: "swarmfolio", State: "error", SavePath: "/data", Files: []string{"show/a"}},
			{Hash: "other", Category: "movies", Progress: 1, SavePath: "/data/show", Files: []string{"a"}},
		},
		files: [][]string{{"show/b", "show/a"}, {"show/b"}, {"show/b"}, {"show/c"}},
	}
	mt := &fakeMTeam{downloadMeta: make(map[int64][]byte)}
	for id := int64(1); id <= 4; id++ {
		mt.candidates = append(mt.candidates, mteam.Torrent{ID: id, Size: 2 * GiB, Free: true, Seeders: 1, Leechers: 10 - id, UploadMultiplier: 1})
		mt.downloadMeta[id] = []byte(fmt.Sprintf("d4:infod6:lengthi1e4:name1:%dee", id))
	}
	cfg := testSettings(t)
	cfg.Strategy.Add.MaxDownloading = 2
	report, err := (Runner{Config: cfg, QBittorrent: qb, MTeam: mt}).Execute(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(qb.deleted) != 1 || !slices.Equal(qb.deleted[0], []string{"old"}) {
		t.Fatalf("cleanup = %v", qb.deleted)
	}
	if !slices.Equal(qb.added, []string{"2.torrent", "4.torrent"}) || report.ProjectedAvailableBytes != 2*TiB-4*GiB {
		t.Fatalf("added = %v, projected = %d", qb.added, report.ProjectedAvailableBytes)
	}
	if len(report.SkippedCandidates) != 2 || !strings.Contains(report.SkippedCandidates[0].Reason, "/data/show/a") || !strings.Contains(report.SkippedCandidates[1].Reason, "/data/show/b") {
		t.Fatalf("skipped = %#v", report.SkippedCandidates)
	}
}

func TestMissingFileListStopsOnlyAdditions(t *testing.T) {
	t.Parallel()
	qb := &fakeQB{
		freeSpace: 2 * TiB,
		torrents: []qbittorrent.Torrent{
			{Hash: "broken", State: "error", Category: "swarmfolio", SavePath: "/data", Files: []string{"old"}},
			{Hash: "pending", State: "metaDL", SavePath: "/data"},
		},
	}
	mt := &fakeMTeam{candidates: []mteam.Torrent{
		{ID: 10, Size: 2 * GiB, Free: true, Seeders: 1, Leechers: 10, UploadMultiplier: 1},
	}}
	_, err := (Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt}).Execute(t.Context(), true)
	if err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("expected missing file list error, got %v", err)
	}
	if len(qb.deleted) != 1 || !slices.Equal(qb.deleted[0], []string{"broken"}) || len(mt.downloads) != 0 {
		t.Fatalf("deleted = %v, downloads = %v", qb.deleted, mt.downloads)
	}
}

func TestInsufficientSpaceStillExecutesCleanupsAndReclaims(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	qb := &fakeQB{
		freeSpace:      800 * GiB,
		preallocateAll: true,
		torrents: []qbittorrent.Torrent{
			{Hash: "nonfree", Name: "nonfree", Category: "swarmfolio", Progress: 0.3, Size: 50 * GiB, State: "downloading", Comment: "50", AddedOn: now.Add(-10 * time.Minute), LastActivity: now},
			{Hash: "seed1", Name: "seed1", Category: "swarmfolio", Progress: 1, Size: 100 * GiB, Popularity: 0.5, State: "uploading", AddedOn: now.Add(-24 * time.Hour), LastActivity: now},
		},
	}
	mt := &fakeMTeam{
		incomplete: []mteam.Torrent{{ID: 50, Name: "nonfree", Size: 50 * GiB, Free: false}},
		candidates: []mteam.Torrent{{ID: 99, Name: "hot", Size: 2 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1}},
	}

	report, err := (Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt, Now: func() time.Time { return now }}).Execute(t.Context(), true)
	if !errors.Is(err, strategy.ErrInsufficientFreeSpace) {
		t.Fatalf("Execute err = %v, want ErrInsufficientFreeSpace", err)
	}
	if len(qb.deleted) != 2 || !slices.Equal(qb.deleted[0], []string{"nonfree"}) || !slices.Equal(qb.deleted[1], []string{"seed1"}) {
		t.Fatalf("deleted = %v, want [[nonfree] [seed1]]", qb.deleted)
	}
	if mt.searchHits != 0 || len(qb.added) != 0 {
		t.Fatalf("unexpected Stage 3 activity: searchHits=%d added=%v", mt.searchHits, qb.added)
	}
	if report.RequiredFreeBytes != 1*TiB || report.ProjectedAvailableBytes != 950*GiB || !report.Cleanups[0].Applied || !report.Reclaims[0].Applied {
		t.Fatalf("report = %#v", report)
	}
}

func TestDeletedTorrentsDoNotBlockStage3PathIndex(t *testing.T) {
	t.Parallel()
	qb := &fakeQB{
		freeSpace: 2 * TiB,
		torrents: []qbittorrent.Torrent{
			// Broken torrent with missing file list and a deleted torrent with overlapping path:
			// both are removed in Stage 1, so Stage 3 must still add the fresh candidate.
			{Hash: "broken-nofiles", Category: "swarmfolio", State: "error", SavePath: "/data"},
			{Hash: "broken-overlap", Category: "swarmfolio", State: "error", SavePath: "/data", Files: []string{"show/ep1.mkv"}},
		},
		files: [][]string{{"show/ep1.mkv"}},
	}
	mt := &fakeMTeam{
		candidates: []mteam.Torrent{{ID: 10, Size: 2 * GiB, Free: true, Seeders: 1, Leechers: 10, UploadMultiplier: 1}},
	}

	report, err := (Runner{Config: testSettings(t), QBittorrent: qb, MTeam: mt}).Execute(t.Context(), true)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(qb.added) != 1 || qb.added[0] != "10.torrent" || len(report.Additions) != 1 {
		t.Fatalf("added = %v, report = %#v", qb.added, report)
	}
}
