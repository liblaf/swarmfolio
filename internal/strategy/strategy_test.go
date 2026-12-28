package strategy

import (
	"errors"
	"testing"
	"time"

	"github.com/liblaf/swarmfolio/internal/qbittorrent"
)

const (
	GiB = 1 << 30
	TiB = 1 << 40
)

var baseNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

type testPlan struct {
	Prepared
	Additions []ScoredOffer
}

func buildPlan(now time.Time, freeSpaceOnDisk int64, torrents []Torrent, incompleteOffers map[int64]Offer, candidates []Offer, cfg Config) (testPlan, error) {
	prep, err := Prepare(now, freeSpaceOnDisk, torrents, incompleteOffers, cfg)
	if err != nil {
		return testPlan{}, err
	}
	var additions []ScoredOffer
	if err := prep.Admit(now, candidates, cfg, func(item ScoredOffer) (bool, error) {
		additions = append(additions, item)
		return true, nil
	}); err != nil {
		return testPlan{}, err
	}
	return testPlan{Prepared: prep, Additions: additions}, nil
}

func defaultCfg() Config {
	return Config{
		Category:              "swarmfolio",
		MinFreeBytes:          1 * TiB,
		MinSizeBytes:          1 * GiB,
		MaxSizeBytes:          128 * GiB,
		EstimatedDownloadRate: 12_500_000, // 100 Mbps
		FreeleechBuffer:       time.Hour,
		MinLeechersPerSeeder:  1.0,
		MaxDownloading:        3,
		GracePeriod:           5 * time.Minute,
	}
}

func TestStage1Cleanups(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	torrents := []Torrent{
		// Unmanaged category: never touched.
		{Hash: "other", Name: "other", Category: "movies", State: "error", Size: 10 * GiB, AddedAt: baseNow.Add(-time.Hour)},
		// Hard abnormal state (no grace period needed).
		{Hash: "err", Name: "err", Category: "swarmfolio", State: "error", Size: 5 * GiB, Progress: 0.5, MTeamID: 1, AddedAt: baseNow.Add(-time.Minute)},
		// Incomplete with <1h freeleech left: unconditional delete even under 5m grace!
		{Hash: "buf", Name: "buf", Category: "swarmfolio", State: "downloading", Size: 10 * GiB, Progress: 0.2, ETASeconds: 300, MTeamID: 2, AddedAt: baseNow.Add(-2 * time.Minute), LastActivity: baseNow},
		// Incomplete with eta=inf and >=5m idle: delete.
		{Hash: "infeta", Name: "infeta", Category: "swarmfolio", State: "downloading", Size: 10 * GiB, Progress: 0.2, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 3, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow.Add(-6 * time.Minute)},
		// Incomplete with eta=inf but just had activity 1m ago and >1h free left: keep!
		{Hash: "infeta-ok", Name: "infeta-ok", Category: "swarmfolio", State: "downloading", Size: 10 * GiB, Progress: 0.2, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 4, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow.Add(-1 * time.Minute)},
		// Incomplete with finite eta exceeding freeleech window: delete.
		{Hash: "slow", Name: "slow", Category: "swarmfolio", State: "downloading", Size: 10 * GiB, Progress: 0.2, ETASeconds: 7200, MTeamID: 5, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
		// Incomplete with huge finite ETA (> 8640000 and > int64 time.Duration limit) while trickling (idle=0): MUST delete!
		{Hash: "huge-eta", Name: "huge-eta", Category: "swarmfolio", State: "downloading", Size: 10 * GiB, Progress: 0.2, ETASeconds: 209_551_422_560, MTeamID: 7, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
		// Incomplete stalledDL with >=5m idle after grace: delete.
		{Hash: "stalled", Name: "stalled", Category: "swarmfolio", State: "stalledDL", Size: 10 * GiB, Progress: 0.2, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 6, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow.Add(-6 * time.Minute)},
		// Incomplete missing from M-Team incomplete list after grace while downloading: delete.
		{Hash: "missing-mt", Name: "missing-mt", Category: "swarmfolio", State: "downloading", Size: 10 * GiB, Progress: 0.2, ETASeconds: 600, MTeamID: 8, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
		// Incomplete missing from M-Team incomplete list while checkingDL (e.g. after reboot): keep!
		{Hash: "checking-mt", Name: "checking-mt", Category: "swarmfolio", State: "checkingDL", Size: 10 * GiB, Progress: 0.2, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 9, AddedAt: baseNow.Add(-2 * time.Hour), LastActivity: baseNow.Add(-2 * time.Hour)},
		// Stopped permanent-free download is not auto-deleted by Swarmfolio.
		{Hash: "stopped-dl", Name: "stopped-dl", Category: "swarmfolio", State: "stoppedDL", Size: 10 * GiB, Progress: 0.2, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 10, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow.Add(-10 * time.Minute)},
		// Completed seed with infinite eta: MUST NOT be deleted!
		{Hash: "seed-ok", Name: "seed-ok", Category: "swarmfolio", State: "uploading", Size: 10 * GiB, Progress: 1, ETASeconds: qbittorrent.InfiniteETASeconds, Popularity: 0.2, AddedAt: baseNow.Add(-2 * 24 * time.Hour), LastActivity: baseNow.Add(-time.Hour)},
		// Completed seed idle >= 30d: MUST NOT be deleted (left to qBittorrent category share limits).
		{Hash: "idle30d", Name: "idle30d", Category: "swarmfolio", State: "stalledUP", Size: 10 * GiB, Progress: 1, Popularity: 5.0, AddedAt: baseNow.Add(-30 * 24 * time.Hour), LastActivity: baseNow.Add(-30 * 24 * time.Hour)},
	}
	incomplete := map[int64]Offer{
		2:  {ID: 2, Free: true, FreeUntil: baseNow.Add(45 * time.Minute)},
		3:  {ID: 3, Free: true, FreeUntil: baseNow.Add(5 * time.Hour)},
		4:  {ID: 4, Free: true, FreeUntil: baseNow.Add(5 * time.Hour)},
		5:  {ID: 5, Free: true, FreeUntil: baseNow.Add(2*time.Hour + 30*time.Minute)},
		6:  {ID: 6, Free: true}, // permanent free
		7:  {ID: 7, Free: true, FreeUntil: baseNow.Add(48 * time.Hour)},
		10: {ID: 10, Free: true}, // permanent free
	}

	plan, err := buildPlan(baseNow, 2*TiB, torrents, incomplete, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool)
	for _, r := range plan.Cleanups {
		got[r.Hash] = true
	}
	for _, want := range []string{"err", "buf", "infeta", "slow", "huge-eta", "stalled", "missing-mt"} {
		if !got[want] {
			t.Errorf("expected %q to be cleaned up, got=%v", want, plan.Cleanups)
		}
	}
	for _, keep := range []string{"other", "infeta-ok", "checking-mt", "stopped-dl", "seed-ok", "idle30d"} {
		if got[keep] {
			t.Errorf("expected %q to be kept, got=%v", keep, plan.Cleanups)
		}
	}
}

func TestStage2ReclaimsAcrossTwoTiersByPopularity(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	// Free space 900 GiB, need 1024 GiB (short by 124 GiB).
	torrents := []Torrent{
		// Completed seeds (evicted strictly by popularity ASC regardless of age):
		{Hash: "seed-hi", Category: "swarmfolio", Progress: 1, Size: 50 * GiB, Popularity: 3.0, AddedAt: baseNow.Add(-10 * 24 * time.Hour), LastActivity: baseNow},
		{Hash: "seed-mid", Category: "swarmfolio", Progress: 1, Size: 50 * GiB, Popularity: 1.5, AddedAt: baseNow.Add(-10 * 24 * time.Hour), LastActivity: baseNow},
		{Hash: "seed-lo", Category: "swarmfolio", Progress: 1, Size: 20 * GiB, Popularity: 0.5, AddedAt: baseNow.Add(-2 * 24 * time.Hour), LastActivity: baseNow},
		// Incomplete downloads (only evicted after all completed seeds): 30 GiB (with 10 GiB AmountLeft)
		{Hash: "dl-hi", Category: "swarmfolio", Progress: 0.5, Size: 30 * GiB, AmountLeft: 10 * GiB, MTeamID: 1, Popularity: 4.0, State: "downloading", AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
		{Hash: "dl-lo", Category: "swarmfolio", Progress: 0.5, Size: 30 * GiB, AmountLeft: 10 * GiB, MTeamID: 2, Popularity: 0.1, State: "downloading", AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
	}
	incomplete := map[int64]Offer{
		1: {ID: 1, Free: true},
		2: {ID: 2, Free: true},
	}
	// freeSpace = 920 GiB, outstanding = 20 GiB => available = 900 GiB, need +124 GiB.
	// Deleting seed-lo (20) + seed-mid (50) + seed-hi (50) = 120 GiB => still short 4 GiB => deletes dl-lo (30 GiB) => total +150 GiB!
	plan, err := buildPlan(baseNow, 920*GiB, torrents, incomplete, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"seed-lo", "seed-mid", "seed-hi", "dl-lo"}
	if len(plan.Reclaims) != len(wantOrder) {
		t.Fatalf("Reclaims = %#v, want %v", plan.Reclaims, wantOrder)
	}
	for i, want := range wantOrder {
		if plan.Reclaims[i].Hash != want {
			t.Fatalf("Reclaims[%d] = %q, want %q", i, plan.Reclaims[i].Hash, want)
		}
	}
}

func TestStage3FiltersRanksAndNeverEvictsSeeds(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	torrents := []Torrent{
		// Already present in another category (dedup by comment MTeamID=100).
		{Hash: "dup", Category: "movies", MTeamID: 100, Progress: 1, Size: 10 * GiB, AddedAt: baseNow.Add(-time.Hour), LastActivity: baseNow},
		// Healthy managed seeds must never be evicted to make room for new additions.
		{Hash: "old-low", Category: "swarmfolio", Progress: 1, Size: 20 * GiB, Popularity: 1.2, AddedAt: baseNow.Add(-8 * 24 * time.Hour), LastActivity: baseNow},
		{Hash: "young", Category: "swarmfolio", Progress: 1, Size: 50 * GiB, Popularity: 0.5, AddedAt: baseNow.Add(-2 * 24 * time.Hour), LastActivity: baseNow},
	}
	candidates := []Offer{
		{ID: 100, Name: "dup-in-other-cat", Size: 10 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
		{ID: 1, Name: "too-small", Size: 500 << 20, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
		{ID: 2, Name: "too-big", Size: 129 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
		{ID: 3, Name: "low-ratio", Size: 10 * GiB, Seeders: 5, Leechers: 4, Free: true, UploadMultiplier: 1},
		{ID: 4, Name: "ratio-exact-1", Size: 10 * GiB, Seeders: 5, Leechers: 5, Free: true, UploadMultiplier: 1},                                             // score = 5/6
		{ID: 5, Name: "double-free-best", Size: 15 * GiB, Seeders: 2, Leechers: 4, Free: true, UploadMultiplier: 2},                                          // score = 8/3
		{ID: 6, Name: "too-short-free", Size: 50 * GiB, Seeders: 1, Leechers: 20, Free: true, UploadMultiplier: 1, FreeUntil: baseNow.Add(90 * time.Minute)}, // 50 GiB @ 100Mbps ~= 71m + 60m = 131m > 90m
		{ID: 7, Name: "too-tight-skip", Size: 30 * GiB, Seeders: 1, Leechers: 50, Free: true, UploadMultiplier: 1},                                           // needs 30 GiB, only 20 GiB spare => skipped without eviction!
	}

	// Start with 1 TiB + 20 GiB available (+20 GiB spare above reserve).
	plan, err := buildPlan(baseNow, 1*TiB+20*GiB, torrents, nil, candidates, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Candidate 7 (30 GiB) exceeds +20 GiB spare -> skipped (must not evict old-low).
	// Candidate 5 (15 GiB, 2x) fits, leaving +5 GiB spare.
	// Candidate 4 (10 GiB) exceeds remaining +5 GiB -> skipped.
	if len(plan.Additions) != 1 || plan.Additions[0].Offer.ID != 5 {
		t.Fatalf("Additions = %#v, want only offer 5", plan.Additions)
	}
	if len(plan.Cleanups) != 0 || len(plan.Reclaims) != 0 {
		t.Fatalf("unexpected removals: cleanups=%#v reclaims=%#v", plan.Cleanups, plan.Reclaims)
	}
}

func TestNegativeAmountLeftPreallocateAndMaxDownloading(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	cfg.PreallocateAll = true
	cfg.MaxDownloading = 2

	torrents := []Torrent{
		// Unmanaged magnet in metaDL (size = -1, amount_left = -1): must not error.
		{Hash: "magnet", Category: "movies", State: "metaDL", Size: -1, AmountLeft: -1, AddedAt: baseNow.Add(-time.Minute)},
		// Finishing torrent with qBittorrent 5.x negative amount_left (-223) and progress > 1: must not error or consume a download slot.
		{Hash: "finishing", Category: "swarmfolio", State: "stalledDL", Size: 2 * GiB, AmountLeft: -223, Progress: 1.000001, MTeamID: 10, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
		// One active managed download (consumes 1 of 2 download slots; 50 GiB left ignored because PreallocateAll=true).
		{Hash: "dl1", Category: "swarmfolio", State: "downloading", Size: 60 * GiB, AmountLeft: 50 * GiB, Progress: 0.2, MTeamID: 11, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
	}
	incomplete := map[int64]Offer{
		11: {ID: 11, Free: true},
	}
	candidates := []Offer{
		{ID: 201, Name: "first", Size: 10 * GiB, Seeders: 1, Leechers: 30, Free: true, UploadMultiplier: 1},
		{ID: 202, Name: "second", Size: 10 * GiB, Seeders: 1, Leechers: 20, Free: true, UploadMultiplier: 1},
	}

	// Free space 1 TiB + 20 GiB: if outstanding (50 GiB) were subtracted, available would drop < 1 TiB and trigger reclaim!
	// With PreallocateAll=true, outstanding is 0 so available is 1 TiB + 20 GiB, and MaxDownloading=2 leaves 1 slot -> only offer 201 added.
	plan, err := buildPlan(baseNow, 1*TiB+20*GiB, torrents, incomplete, candidates, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if plan.OutstandingBytes != 0 || len(plan.Reclaims) != 0 {
		t.Fatalf("OutstandingBytes=%d Reclaims=%v, want 0 and empty", plan.OutstandingBytes, plan.Reclaims)
	}
	if len(plan.Additions) != 1 || plan.Additions[0].Offer.ID != 201 {
		t.Fatalf("Additions = %#v, want only offer 201 due to MaxDownloading=2", plan.Additions)
	}
}

func TestEdgeCasesZeroTimestampsCheckingStateAndSamePassDedup(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	torrents := []Torrent{
		// Brand-new torrent with zero AddedAt/LastActivity must not look 292 years old.
		{Hash: "zero-ts", Category: "swarmfolio", State: "downloading", Size: 5 * GiB, Progress: 0.1, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 1},
		// Moving torrent with infinite ETA and >1h free left must not be killed mid-move.
		{Hash: "moving", Category: "swarmfolio", State: "moving", Size: 10 * GiB, Progress: 0.5, ETASeconds: qbittorrent.InfiniteETASeconds, MTeamID: 2, AddedAt: baseNow.Add(-15 * time.Minute), LastActivity: baseNow.Add(-10 * time.Minute)},
		// Dead torrent cleaned up in Stage 1 must NOT be re-added in Stage 3 of the same pass.
		{Hash: "dead", Category: "swarmfolio", State: "error", Size: 10 * GiB, Progress: 0.1, MTeamID: 3, AddedAt: baseNow.Add(-10 * time.Minute), LastActivity: baseNow},
	}
	incomplete := map[int64]Offer{
		1: {ID: 1, Free: true, FreeUntil: baseNow.Add(10 * time.Hour)},
		2: {ID: 2, Free: true, FreeUntil: baseNow.Add(10 * time.Hour)},
	}
	candidates := []Offer{
		{ID: 3, Name: "just-deleted", Size: 10 * GiB, Seeders: 1, Leechers: 50, Free: true, UploadMultiplier: 2},
		{ID: 4, Name: "fresh", Size: 10 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
	}

	plan, err := buildPlan(baseNow, 2*TiB, torrents, incomplete, candidates, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Cleanups) != 1 || plan.Cleanups[0].Hash != "dead" {
		t.Fatalf("Cleanups = %#v, want only [dead]", plan.Cleanups)
	}
	if len(plan.Additions) != 1 || plan.Additions[0].Offer.ID != 4 {
		t.Fatalf("Additions = %#v, want only offer 4 (offer 3 deduped)", plan.Additions)
	}
}

func TestMissingFilesDoesNotHallucinateDiskSpace(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	// Free space is 980 GiB (short of 1 TiB by 44 GiB).
	// A completed missingFiles torrent (100 GiB, AmountLeft=0) has no files on disk,
	// so cleaning it up must credit 0 bytes and Stage 2 must still reclaim a real seed!
	torrents := []Torrent{
		{Hash: "missing-done", Category: "swarmfolio", State: "missingFiles", Progress: 1, Size: 100 * GiB, AmountLeft: 0, AddedAt: baseNow.Add(-time.Hour), LastActivity: baseNow},
		{Hash: "missing-dl", Category: "swarmfolio", State: "missingFiles", Progress: 0.5, Size: 100 * GiB, AmountLeft: 20 * GiB, AddedAt: baseNow.Add(-time.Hour), LastActivity: baseNow},
		{Hash: "real-seed", Category: "swarmfolio", State: "uploading", Progress: 1, Size: 50 * GiB, Popularity: 2.0, AddedAt: baseNow.Add(-8 * 24 * time.Hour), LastActivity: baseNow},
	}
	// freeSpace=980 GiB, outstanding=20 GiB -> available=960 GiB.
	// Cleanup missing-done (+0) + missing-dl (+20 GiB outstanding only) -> 980 GiB (< 1024 GiB).
	// Stage 2 must reclaim real-seed (+50 GiB -> 1030 GiB >= 1024 GiB).
	prep, err := Prepare(baseNow, 980*GiB, torrents, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.Cleanups) != 2 || len(prep.Reclaims) != 1 || prep.Reclaims[0].Hash != "real-seed" {
		t.Fatalf("cleanups=%#v reclaims=%#v", prep.Cleanups, prep.Reclaims)
	}
	if prep.ProjectedAvail != 1030*GiB {
		t.Fatalf("ProjectedAvail = %d, want %d", prep.ProjectedAvail, 1030*GiB)
	}

	// With PreallocateAll=true, missing-dl also credits 0 bytes -> deleting all managed
	// torrents still cannot restore 1 TiB if only 50 GiB real-seed exists,
	// yet Prepare still returns the cleanups and reclaims so apply can relieve disk pressure.
	cfg.PreallocateAll = true
	prepShort, err := Prepare(baseNow, 950*GiB, torrents, nil, cfg)
	if !errors.Is(err, ErrInsufficientFreeSpace) {
		t.Fatalf("Prepare err = %v, want ErrInsufficientFreeSpace", err)
	}
	if len(prepShort.Cleanups) != 2 || len(prepShort.Reclaims) != 1 || prepShort.Reclaims[0].Hash != "real-seed" {
		t.Fatalf("shortfall plan cleanups=%#v reclaims=%#v", prepShort.Cleanups, prepShort.Reclaims)
	}
	if prepShort.AdditionLimit != 0 || prepShort.ProjectedAvail != 1000*GiB {
		t.Fatalf("shortfall plan limit=%d projected=%d", prepShort.AdditionLimit, prepShort.ProjectedAvail)
	}
}

func TestAdmitSkipsPropagatesErrorsAndTieBreaksDeterministically(t *testing.T) {
	t.Parallel()
	cfg := defaultCfg()
	cfg.MaxDownloading = 2
	prep, err := Prepare(baseNow, 1*TiB+25*GiB, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Offers 10 and 20 tie on score = 5.0; offer 20 has more leechers (20 vs 10) -> ranked first.
	// Offers with ID<=0 or UploadMultiplier<=0 must be ignored.
	candidates := []Offer{
		{ID: 0, Name: "zero-id", Size: 10 * GiB, Seeders: 1, Leechers: 99, Free: true, UploadMultiplier: 2},
		{ID: 5, Name: "zero-mult", Size: 10 * GiB, Seeders: 1, Leechers: 99, Free: true, UploadMultiplier: 0},
		{ID: 10, Name: "tie-lo-leech", Size: 10 * GiB, Seeders: 1, Leechers: 10, Free: true, UploadMultiplier: 1},
		{ID: 20, Name: "tie-hi-leech", Size: 10 * GiB, Seeders: 3, Leechers: 20, Free: true, UploadMultiplier: 1},
		{ID: 30, Name: "third", Size: 10 * GiB, Seeders: 2, Leechers: 9, Free: true, UploadMultiplier: 1},
	}

	var admitted []int64
	if err := prep.Admit(baseNow, candidates, cfg, func(item ScoredOffer) (bool, error) {
		if item.Offer.ID == 20 {
			return false, nil // skip without consuming slot or disk
		}
		admitted = append(admitted, item.Offer.ID)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(admitted) != 2 || admitted[0] != 10 || admitted[1] != 30 {
		t.Fatalf("admitted = %v, want [10 30]", admitted)
	}
	if prep.ProjectedAvail != 1*TiB+5*GiB {
		t.Fatalf("ProjectedAvail = %d, want %d", prep.ProjectedAvail, 1*TiB+5*GiB)
	}

	// Error from accept must abort Admit immediately.
	prepErr, err := Prepare(baseNow, 2*TiB, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("boom")
	calls := 0
	err = prepErr.Admit(baseNow, candidates, cfg, func(ScoredOffer) (bool, error) {
		calls++
		return false, sentinel
	})
	if !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("Admit err = %v calls = %d, want %v and 1", err, calls, sentinel)
	}
}
