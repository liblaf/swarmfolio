// Package strategy implements Swarmfolio's stateless three-stage brush planner:
//  1. Cleanup abnormal, timed-out, and 7d-idle torrents.
//  2. Reclaim managed torrents (by popularity ASC, unbounded) if free space < MinFreeBytes.
//  3. Filter, rank, and admit up to MaxAdditions free offers while keeping >= MinFreeBytes.
package strategy

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/liblaf/swarmfolio/internal/qbittorrent"
)

// Offer is a free candidate or an incomplete account torrent from M-Team.
type Offer struct {
	ID               int64
	Name             string
	Size             int64
	Seeders          int64
	Leechers         int64
	Free             bool
	UploadMultiplier int
	FreeUntil        time.Time // Zero means permanent free when Free is true.
}

// ScoredOffer is an eligible candidate paired with its ranking score.
type ScoredOffer struct {
	Offer Offer
	Score float64
}

// Torrent is qBittorrent's current view of a torrent.
type Torrent struct {
	Hash         string
	Name         string
	MTeamID      int64 // 0 when comment is not an M-Team numeric ID.
	Size         int64
	AmountLeft   int64
	Progress     float64
	Popularity   float64
	Availability float64
	SeedingTime  time.Duration
	AddedAt      time.Time
	LastActivity time.Time
	ETASeconds   int64
	State        string
	Category     string
}

// Config controls all thresholds of the strategy.
type Config struct {
	Category              string
	MinFreeBytes          int64
	PreallocateAll        bool
	MinSizeBytes          int64
	MaxSizeBytes          int64
	EstimatedDownloadRate int64 // Bytes per second.
	FreeleechBuffer       time.Duration
	MinLeechersPerSeeder  float64
	MaxAdditions          int
	MaxDownloading        int
	GracePeriod           time.Duration
	MinSeedingTime        time.Duration
	MaxIdle               time.Duration
}

// Removal is a managed torrent scheduled for deletion (always with deleteFiles=true).
type Removal struct {
	Hash       string
	Name       string
	Size       int64
	Popularity float64
	Reason     string
}

// Prepared holds Stages 1 and 2 plus the remaining state needed for Stage 3.
type Prepared struct {
	Cleanups          []Removal
	Reclaims          []Removal
	AdditionLimit     int // Effective Stage 3 cap after applying MaxDownloading slots.
	FreeSpaceBytes    int64
	OutstandingBytes  int64
	AvailableBytes    int64
	ProjectedAvail    int64
	RequiredFreeBytes int64
	existingIDs       map[int64]bool
}

// IsAbnormalState reports whether state is a hard qBittorrent error state that
// is cleaned up unconditionally without consulting M-Team.
func IsAbnormalState(state string) bool {
	switch strings.ToLower(state) {
	case "error", "missingfiles", "unknown":
		return true
	default:
		return false
	}
}

// CanAdd reports whether Stage 3 has both an open download slot and enough
// projected free space above the reserve to fit at least minSizeBytes.
func (p Prepared) CanAdd(minSizeBytes int64) bool {
	return p.AdditionLimit > 0 && p.ProjectedAvail-minSizeBytes >= p.RequiredFreeBytes
}

// RankCandidates filters eligible offers (deduplicated against all torrents
// present at the start of this pass, including ones removed in Stages 1–2) and
// orders them highest score first.
func (p Prepared) RankCandidates(now time.Time, candidates []Offer, cfg Config) []ScoredOffer {
	seen := make(map[int64]bool, len(candidates))
	var ranked []ScoredOffer
	for _, offer := range candidates {
		if offer.ID <= 0 || seen[offer.ID] || p.existingIDs[offer.ID] {
			continue
		}
		seen[offer.ID] = true
		if !candidateEligible(now, offer, cfg) {
			continue
		}
		score := float64(offer.UploadMultiplier) * float64(offer.Leechers) / float64(offer.Seeders+1)
		ranked = append(ranked, ScoredOffer{Offer: offer, Score: score})
	}
	slices.SortStableFunc(ranked, func(a, b ScoredOffer) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(b.Offer.Leechers, a.Offer.Leechers),
			cmp.Compare(b.Offer.ID, a.Offer.ID),
		)
	})
	return ranked
}

// Admit runs Stage 3 over ranked eligible candidates, invoking accept for each
// offer that fits within AdditionLimit and RequiredFreeBytes. Returning
// (true, nil) consumes one slot and deducts the offer's size from
// ProjectedAvail; returning (false, nil) skips the offer without consuming
// either.
func (p *Prepared) Admit(now time.Time, candidates []Offer, cfg Config, accept func(ScoredOffer) (bool, error)) error {
	if !p.CanAdd(cfg.MinSizeBytes) {
		return nil
	}
	for _, item := range p.RankCandidates(now, candidates, cfg) {
		if !p.CanAdd(cfg.MinSizeBytes) {
			break
		}
		if p.ProjectedAvail-item.Offer.Size < p.RequiredFreeBytes {
			continue
		}
		ok, err := accept(item)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		p.AdditionLimit--
		p.ProjectedAvail -= item.Offer.Size
	}
	return nil
}

// Prepare computes Stages 1 and 2 and returns the remaining Stage 3 capacity.
func Prepare(now time.Time, freeSpaceOnDisk int64, torrents []Torrent, incompleteOffers map[int64]Offer, cfg Config) (Prepared, error) {
	if now.IsZero() {
		return Prepared{}, errors.New("strategy: now is required")
	}
	if freeSpaceOnDisk < 0 {
		return Prepared{}, errors.New("strategy: free space cannot be negative")
	}
	if cfg.MinFreeBytes < 0 || cfg.MaxAdditions < 0 || cfg.MaxDownloading < 0 {
		return Prepared{}, errors.New("strategy: negative limits are invalid")
	}

	var outstanding int64
	existingIDs := make(map[int64]bool, len(torrents))
	for _, t := range torrents {
		if !cfg.PreallocateAll && t.AmountLeft > 0 {
			outstanding += t.AmountLeft
		}
		if t.MTeamID > 0 {
			existingIDs[t.MTeamID] = true
		}
	}

	available := freeSpaceOnDisk - outstanding
	out := Prepared{
		FreeSpaceBytes:    freeSpaceOnDisk,
		OutstandingBytes:  outstanding,
		AvailableBytes:    available,
		RequiredFreeBytes: cfg.MinFreeBytes,
	}

	// Stage 1: Cleanup abnormal, non-free/over-ETA, and 7d-idle managed torrents.
	projected := available
	var remaining []Torrent
	for _, t := range torrents {
		if t.Category != cfg.Category {
			continue
		}
		reason, remove, err := cleanupReason(now, t, incompleteOffers, cfg)
		if err != nil {
			return Prepared{}, err
		}
		if remove {
			out.Cleanups = append(out.Cleanups, Removal{
				Hash:       t.Hash,
				Name:       t.Name,
				Size:       t.Size,
				Popularity: t.Popularity,
				Reason:     reason,
			})
			projected += reclaimedBytes(t, cfg.PreallocateAll)
			continue
		}
		remaining = append(remaining, t)
	}

	// Partition remaining managed torrents into the 3 eviction tiers:
	//   tier1: completed & seeded >= MinSeedingTime (7d+)
	//   tier2: completed & seeded < MinSeedingTime
	//   tier3: incomplete downloads
	var tier1, tier2, tier3 []Torrent
	for _, t := range remaining {
		switch {
		case t.Progress >= 1 && t.SeedingTime >= cfg.MinSeedingTime:
			tier1 = append(tier1, t)
		case t.Progress >= 1:
			tier2 = append(tier2, t)
		default:
			tier3 = append(tier3, t)
		}
	}
	sortByPopularityAsc(tier1)
	sortByPopularityAsc(tier2)
	sortByPopularityAsc(tier3)

	// Stage 2: Reclaim managed torrents until projected >= MinFreeBytes (unbounded).
	reclaimFrom := func(pool *[]Torrent, reason string) {
		for projected < cfg.MinFreeBytes && len(*pool) > 0 {
			t := (*pool)[0]
			*pool = (*pool)[1:]
			out.Reclaims = append(out.Reclaims, Removal{
				Hash:       t.Hash,
				Name:       t.Name,
				Size:       t.Size,
				Popularity: t.Popularity,
				Reason:     reason,
			})
			projected += reclaimedBytes(t, cfg.PreallocateAll)
		}
	}
	reclaimFrom(&tier1, "reclaim free space (7d+ seed)")
	reclaimFrom(&tier2, "reclaim free space (<7d seed)")
	reclaimFrom(&tier3, "reclaim free space (incomplete)")

	if projected < cfg.MinFreeBytes {
		return Prepared{}, fmt.Errorf("cannot restore %d bytes of free space even after deleting all managed torrents (projected available %d bytes)", cfg.MinFreeBytes, projected)
	}

	additionLimit := cfg.MaxAdditions
	if cfg.MaxDownloading > 0 {
		slots := max(0, cfg.MaxDownloading-len(tier3))
		if slots < additionLimit {
			additionLimit = slots
		}
	}

	out.AdditionLimit = additionLimit
	out.ProjectedAvail = projected
	out.existingIDs = existingIDs
	return out, nil
}

// reclaimedBytes returns the projected increase in available space after
// deleting t with deleteFiles=true. Torrents in missingFiles have no payload on
// disk, so deleting them only releases any unallocated outstanding reservation.
func reclaimedBytes(t Torrent, preallocateAll bool) int64 {
	outstanding := int64(0)
	if !preallocateAll && t.AmountLeft > 0 {
		outstanding = t.AmountLeft
	}
	if strings.EqualFold(t.State, "missingfiles") {
		return outstanding
	}
	return max(max(int64(0), t.Size), outstanding)
}

func cleanupReason(now time.Time, t Torrent, incompleteOffers map[int64]Offer, cfg Config) (string, bool, error) {
	if IsAbnormalState(t.State) {
		return "abnormal state: " + t.State, true, nil
	}
	state := strings.ToLower(t.State)

	var age time.Duration
	if !t.AddedAt.IsZero() {
		age = nonNegativeDuration(now.Sub(t.AddedAt))
	}
	lastActivity := t.LastActivity
	if lastActivity.IsZero() {
		lastActivity = t.AddedAt
	}
	var idle time.Duration
	if !lastActivity.IsZero() {
		idle = nonNegativeDuration(now.Sub(lastActivity))
	}

	if t.Progress < 1 {
		if t.MTeamID <= 0 {
			return "", false, fmt.Errorf("strategy: managed incomplete torrent %q (%s) has no M-Team ID in comment", t.Name, t.Hash)
		}
		if offer, ok := incompleteOffers[t.MTeamID]; ok {
			if !offer.Free {
				return "no longer free", true, nil
			}
			if !offer.FreeUntil.IsZero() {
				remaining := offer.FreeUntil.Sub(now) - cfg.FreeleechBuffer
				if remaining < 0 {
					return "freeleech buffer exceeded", true, nil
				}
				if age >= cfg.GracePeriod && !checkingState(state) {
					if qbittorrent.IsInfiniteETA(t.ETASeconds) {
						if idle >= cfg.GracePeriod {
							return "infinite eta on timed freeleech", true, nil
						}
					} else if float64(t.ETASeconds) > remaining.Seconds() {
						return "eta exceeds freeleech", true, nil
					}
				}
			}
		} else if age >= cfg.GracePeriod {
			return "missing from M-Team incomplete list", true, nil
		}

		if age >= cfg.GracePeriod {
			if state == "stoppeddl" || state == "pauseddl" {
				return "stopped download", true, nil
			}
			if state == "stalleddl" && idle >= cfg.GracePeriod {
				return "stalled download", true, nil
			}
			if !checkingState(state) && t.Availability < 1 {
				return "availability below 1", true, nil
			}
		}
		return "", false, nil
	}

	// Completed seeding torrents.
	if idle >= cfg.MaxIdle {
		return "idle without upload", true, nil
	}
	return "", false, nil
}

func candidateEligible(now time.Time, offer Offer, cfg Config) bool {
	if offer.ID <= 0 || !offer.Free || offer.UploadMultiplier < 1 || cfg.EstimatedDownloadRate <= 0 {
		return false
	}
	if offer.Size < cfg.MinSizeBytes || offer.Size > cfg.MaxSizeBytes {
		return false
	}
	if offer.Seeders < 1 || offer.Leechers < 0 {
		return false
	}
	if float64(offer.Leechers)/float64(offer.Seeders) < cfg.MinLeechersPerSeeder {
		return false
	}
	if !offer.FreeUntil.IsZero() {
		estSeconds := float64(offer.Size) / float64(cfg.EstimatedDownloadRate)
		needed := estSeconds + cfg.FreeleechBuffer.Seconds()
		if offer.FreeUntil.Sub(now).Seconds() <= needed {
			return false
		}
	}
	return true
}

func checkingState(state string) bool {
	return state == "checkingdl" || state == "checkingup" || state == "checkingresumedata" || state == "allocating" || state == "moving"
}

func sortByPopularityAsc(torrents []Torrent) {
	slices.SortStableFunc(torrents, func(a, b Torrent) int {
		return cmp.Compare(a.Popularity, b.Popularity)
	})
}

func nonNegativeDuration(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d
}
