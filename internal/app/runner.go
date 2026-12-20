// Package app orchestrates one stateless Swarmfolio plan or apply pass.
package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/liblaf/swarmfolio/internal/config"
	"github.com/liblaf/swarmfolio/internal/mteam"
	"github.com/liblaf/swarmfolio/internal/qbittorrent"
	"github.com/liblaf/swarmfolio/internal/strategy"
)

const maxRefusedDownloads = 3

type QBittorrent interface {
	Torrents(context.Context, bool) ([]qbittorrent.Torrent, error)
	Storage(context.Context, string, string) (qbittorrent.Storage, error)
	FreeSpace(context.Context) (int64, error)
	ParseMetadata(context.Context, []byte) ([]string, error)
	Add(context.Context, qbittorrent.AddRequest) error
	Delete(context.Context, []string, bool) error
}

type MTeam interface {
	Search(context.Context) ([]mteam.Torrent, error)
	Incomplete(context.Context) ([]mteam.Torrent, error)
	Download(context.Context, int64) ([]byte, error)
}

type Runner struct {
	Config      config.Settings
	QBittorrent QBittorrent
	MTeam       MTeam
	Now         func() time.Time
}

type Report struct {
	Mode                    string             `json:"mode"`
	GeneratedAt             time.Time          `json:"generated_at"`
	ConfigPath              string             `json:"config_path,omitempty"`
	FreeSpaceBytes          int64              `json:"free_space_bytes"`
	OutstandingBytes        int64              `json:"outstanding_bytes"`
	AvailableBytes          int64              `json:"available_bytes"`
	ProjectedAvailableBytes int64              `json:"projected_available_bytes"`
	RequiredFreeBytes       int64              `json:"required_free_bytes"`
	TorrentCount            int                `json:"torrent_count"`
	CandidateCount          int                `json:"candidate_count"`
	Cleanups                []RemovalReport    `json:"cleanups"`
	Reclaims                []RemovalReport    `json:"reclaims"`
	Additions               []AdditionReport   `json:"additions"`
	SkippedCandidates       []SkippedCandidate `json:"skipped_candidates,omitempty"`
	Error                   string             `json:"error,omitempty"`
}

type RemovalReport struct {
	Hash       string  `json:"hash"`
	Name       string  `json:"name"`
	SizeBytes  int64   `json:"size_bytes"`
	Popularity float64 `json:"popularity"`
	Reason     string  `json:"reason"`
	Applied    bool    `json:"applied"`
}

type AdditionReport struct {
	CandidateID      int64      `json:"candidate_id"`
	Name             string     `json:"name"`
	SizeBytes        int64      `json:"size_bytes"`
	Seeders          int64      `json:"seeders"`
	Leechers         int64      `json:"leechers"`
	UploadMultiplier int        `json:"upload_multiplier"`
	Score            float64    `json:"score"`
	FreeUntil        *time.Time `json:"free_until"`
	Applied          bool       `json:"applied"`
}

type SkippedCandidate struct {
	CandidateID int64  `json:"candidate_id"`
	Reason      string `json:"reason"`
}

func (r Runner) Execute(ctx context.Context, apply bool) (report Report, runErr error) {
	defer func() {
		if runErr != nil {
			report.Error = runErr.Error()
		}
	}()
	nowFn := r.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	mode := "plan"
	if apply {
		mode = "apply"
	}
	report = Report{
		Mode:        mode,
		GeneratedAt: now,
		ConfigPath:  r.Config.Path,
		Cleanups:    []RemovalReport{},
		Reclaims:    []RemovalReport{},
		Additions:   []AdditionReport{},
	}
	if r.QBittorrent == nil || r.MTeam == nil {
		return report, errors.New("app: qBittorrent and M-Team clients are required")
	}

	storage, err := r.QBittorrent.Storage(ctx, r.Config.QBittorrent.Category, "")
	if err != nil {
		return report, err
	}
	torrents, err := r.QBittorrent.Torrents(ctx, apply)
	if err != nil {
		return report, fmt.Errorf("list qBittorrent torrents: %w", err)
	}
	freeSpace, err := r.QBittorrent.FreeSpace(ctx)
	if err != nil {
		return report, fmt.Errorf("read qBittorrent free_space_on_disk: %w", err)
	}
	report.TorrentCount = len(torrents)

	hasIncompleteManaged := false
	existingHashes := make(map[string]bool, len(torrents))
	stratTorrents := make([]strategy.Torrent, len(torrents))
	for i, t := range torrents {
		existingHashes[strings.ToLower(t.Hash)] = true
		mtID, _ := qbittorrent.ParseMTeamID(t.Comment)
		if t.Category == r.Config.QBittorrent.Category && t.Progress < 1 && !strategy.IsAbnormalState(t.State) {
			hasIncompleteManaged = true
		}
		stratTorrents[i] = strategy.Torrent{
			Hash:         t.Hash,
			Name:         t.Name,
			MTeamID:      mtID,
			Size:         t.Size,
			AmountLeft:   t.AmountLeft,
			Progress:     t.Progress,
			Popularity:   t.Popularity,
			AddedAt:      t.AddedOn,
			LastActivity: t.LastActivity,
			ETASeconds:   t.ETASeconds,
			State:        t.State,
			Category:     t.Category,
		}
	}

	incompleteOffers := make(map[int64]strategy.Offer)
	if hasIncompleteManaged {
		rawOffers, err := r.MTeam.Incomplete(ctx)
		if err != nil {
			return report, fmt.Errorf("fetch M-Team incomplete torrents: %w", err)
		}
		for _, o := range rawOffers {
			incompleteOffers[o.ID] = toStrategyOffer(o)
		}
	}

	stratCfg := strategy.Config{
		Category:              r.Config.QBittorrent.Category,
		MinFreeBytes:          r.Config.Strategy.MinFreeBytes,
		PreallocateAll:        storage.PreallocateAll,
		MinSizeBytes:          r.Config.Strategy.Add.MinSizeBytes,
		MaxSizeBytes:          r.Config.Strategy.Add.MaxSizeBytes,
		EstimatedDownloadRate: r.Config.Strategy.Add.EstimatedDownloadRate,
		FreeleechBuffer:       r.Config.Strategy.FreeleechBuffer,
		MinLeechersPerSeeder:  r.Config.Strategy.Add.MinLeechersPerSeeder,
		MaxDownloading:        r.Config.Strategy.Add.MaxDownloading,
		GracePeriod:           r.Config.Strategy.Cleanup.GracePeriod,
	}

	prep, err := strategy.Prepare(now, freeSpace, stratTorrents, incompleteOffers, stratCfg)
	if err != nil {
		return report, err
	}
	report.FreeSpaceBytes = prep.FreeSpaceBytes
	report.OutstandingBytes = prep.OutstandingBytes
	report.AvailableBytes = prep.AvailableBytes
	report.ProjectedAvailableBytes = prep.ProjectedAvail
	report.RequiredFreeBytes = prep.RequiredFreeBytes
	report.Cleanups = toRemovalReports(prep.Cleanups)
	report.Reclaims = toRemovalReports(prep.Reclaims)

	if apply {
		if err := r.applyDeletes(ctx, report.Cleanups); err != nil {
			return report, fmt.Errorf("apply cleanups: %w", err)
		}
		if err := r.applyDeletes(ctx, report.Reclaims); err != nil {
			return report, fmt.Errorf("apply disk reclaims: %w", err)
		}
	}

	if !prep.CanAdd(stratCfg.MinSizeBytes) {
		return report, nil
	}

	rawCandidates, err := r.MTeam.Search(ctx)
	if err != nil {
		return report, fmt.Errorf("search M-Team free torrents: %w", err)
	}
	report.CandidateCount = len(rawCandidates)
	stratCandidates := make([]strategy.Offer, len(rawCandidates))
	for i, c := range rawCandidates {
		stratCandidates[i] = toStrategyOffer(c)
	}

	var paths qbittorrent.PathIndex
	refused := 0
	admitErr := prep.Admit(now, stratCandidates, stratCfg, func(item strategy.ScoredOffer) (bool, error) {
		if apply {
			if paths == nil {
				paths, err = qbittorrent.NewPathIndex(torrents)
				if err != nil {
					return false, err
				}
			}
			data, err := r.MTeam.Download(ctx, item.Offer.ID)
			if err != nil {
				var dlRefused *mteam.DownloadRefusedError
				switch {
				case errors.Is(err, mteam.ErrTorrentDownloadLimit):
					report.SkippedCandidates = append(report.SkippedCandidates, SkippedCandidate{
						CandidateID: item.Offer.ID,
						Reason:      "daily torrent download limit reached",
					})
					return false, nil
				case errors.As(err, &dlRefused) && refused < maxRefusedDownloads:
					refused++
					report.SkippedCandidates = append(report.SkippedCandidates, SkippedCandidate{
						CandidateID: item.Offer.ID,
						Reason:      fmt.Sprintf("M-Team download refused with API error %d", dlRefused.Code),
					})
					return false, nil
				default:
					return false, fmt.Errorf("download M-Team torrent %d: %w", item.Offer.ID, err)
				}
			}

			id := strconv.FormatInt(item.Offer.ID, 10)
			stamped, hashes, err := qbittorrent.SetTorrentComment(data, id)
			if err != nil {
				return false, fmt.Errorf("stamp comment on M-Team torrent %d: %w", item.Offer.ID, err)
			}
			if existingHashes[hashes.V1] || existingHashes[hashes.V2] {
				report.SkippedCandidates = append(report.SkippedCandidates, SkippedCandidate{
					CandidateID: item.Offer.ID,
					Reason:      "already in qBittorrent (duplicate info_hash)",
				})
				return false, nil
			}
			files, err := r.QBittorrent.ParseMetadata(ctx, stamped)
			if err != nil {
				return false, fmt.Errorf("parse M-Team torrent %d: %w", item.Offer.ID, err)
			}
			if conflict := paths.Reserve(storage, files, "M-Team "+id); conflict != "" {
				report.SkippedCandidates = append(report.SkippedCandidates, SkippedCandidate{
					CandidateID: item.Offer.ID,
					Reason:      conflict,
				})
				return false, nil
			}
			if err := r.QBittorrent.Add(ctx, qbittorrent.AddRequest{
				Metainfo:     stamped,
				MetainfoName: id + ".torrent",
				Category:     r.Config.QBittorrent.Category,
				AutoTMM:      true,
			}); err != nil {
				return false, fmt.Errorf("add M-Team torrent %d: %w", item.Offer.ID, err)
			}
			existingHashes[hashes.V1] = true
			existingHashes[hashes.V2] = true
		}

		rep := AdditionReport{
			CandidateID:      item.Offer.ID,
			Name:             item.Offer.Name,
			SizeBytes:        item.Offer.Size,
			Seeders:          item.Offer.Seeders,
			Leechers:         item.Offer.Leechers,
			UploadMultiplier: item.Offer.UploadMultiplier,
			Score:            item.Score,
			Applied:          apply,
		}
		if !item.Offer.FreeUntil.IsZero() {
			t := item.Offer.FreeUntil
			rep.FreeUntil = &t
		}
		report.Additions = append(report.Additions, rep)
		return true, nil
	})
	report.ProjectedAvailableBytes = prep.ProjectedAvail
	return report, admitErr
}

func (r Runner) applyDeletes(ctx context.Context, removals []RemovalReport) error {
	if len(removals) == 0 {
		return nil
	}
	hashes := make([]string, len(removals))
	for i, rem := range removals {
		hashes[i] = rem.Hash
	}
	if err := r.QBittorrent.Delete(ctx, hashes, true); err != nil {
		return err
	}
	for i := range removals {
		removals[i].Applied = true
	}
	return nil
}

func toStrategyOffer(t mteam.Torrent) strategy.Offer {
	return strategy.Offer{
		ID:               t.ID,
		Name:             t.Name,
		Size:             t.Size,
		Seeders:          t.Seeders,
		Leechers:         t.Leechers,
		Free:             t.Free,
		UploadMultiplier: t.UploadMultiplier,
		FreeUntil:        t.FreeUntil,
	}
}

func toRemovalReports(removals []strategy.Removal) []RemovalReport {
	out := make([]RemovalReport, len(removals))
	for i, r := range removals {
		out[i] = RemovalReport{
			Hash:       r.Hash,
			Name:       r.Name,
			SizeBytes:  r.Size,
			Popularity: r.Popularity,
			Reason:     r.Reason,
		}
	}
	return out
}
