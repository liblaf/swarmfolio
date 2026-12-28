package cli

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/liblaf/swarmfolio/internal/config"
	"github.com/liblaf/swarmfolio/internal/qbittorrent"
)

const maxMetainfoFileBytes = 16 << 20

type qbtTorrentOutput struct {
	Hash               string    `json:"hash"`
	Name               string    `json:"name"`
	Size               int64     `json:"size"`
	AmountLeft         int64     `json:"amount_left"`
	Progress           float64   `json:"progress"`
	Popularity         float64   `json:"popularity"`
	Availability       float64   `json:"availability"`
	SeedingTimeSeconds int64     `json:"seeding_time_seconds"`
	AddedOn            time.Time `json:"added_on,omitzero"`
	LastActivity       time.Time `json:"last_activity,omitzero"`
	ETASeconds         int64     `json:"eta_seconds"`
	State              string    `json:"state"`
	Category           string    `json:"category"`
	Comment            string    `json:"comment"`
	MTeamID            int64     `json:"mteam_id,omitempty"`
}

type qbtCategoryOutput struct {
	Name                string `json:"name"`
	SavePath            string `json:"save_path"`
	ManagedBySwarmfolio bool   `json:"managed_by_swarmfolio"`
}

type qbtAddResult struct {
	MTeamID    int64  `json:"mteam_id,omitempty"`
	InfoHashV1 string `json:"info_hash_v1"`
	InfoHashV2 string `json:"info_hash_v2"`
	Category   string `json:"category,omitempty"`
	SavePath   string `json:"save_path,omitempty"`
	Comment    string `json:"comment,omitempty"`
	AutoTMM    bool   `json:"auto_tmm"`
	Stopped    bool   `json:"stopped"`
}

func (o *options) qbtCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "qbt",
		Short: "Inspect and add torrents in qBittorrent (JSON output)",
	}
	cmd.AddCommand(
		o.qbtListCommand(),
		o.qbtCategoriesCommand(),
		o.qbtAddCommand(),
	)
	return cmd
}

func (o *options) qbtListCommand() *cobra.Command {
	var category, state string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List torrents in qBittorrent (outputs JSON array)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			qbt, err := o.newQBittorrentClient(settings)
			if err != nil {
				return err
			}
			torrents, err := qbt.Torrents(cmd.Context(), false)
			if err != nil {
				return err
			}
			filterCategory := cmd.Flags().Changed("category")
			filterState := strings.TrimSpace(state)
			out := make([]qbtTorrentOutput, 0, len(torrents))
			for _, t := range torrents {
				if filterCategory && t.Category != category {
					continue
				}
				if filterState != "" && !strings.EqualFold(t.State, filterState) {
					continue
				}
				item := qbtTorrentOutput{
					Hash:               t.Hash,
					Name:               t.Name,
					Size:               t.Size,
					AmountLeft:         t.AmountLeft,
					Progress:           t.Progress,
					Popularity:         t.Popularity,
					Availability:       t.Availability,
					SeedingTimeSeconds: int64(t.SeedingTime / time.Second),
					AddedOn:            t.AddedOn,
					LastActivity:       t.LastActivity,
					ETASeconds:         t.ETASeconds,
					State:              t.State,
					Category:           t.Category,
					Comment:            t.Comment,
				}
				if id, ok := qbittorrent.ParseMTeamID(t.Comment); ok {
					item.MTeamID = id
				}
				out = append(out, item)
			}
			return writeJSON(o.stdout, out)
		},
	}
	cmd.Flags().StringVar(&category, "category", "", "filter by exact qBittorrent category (pass \"\" for uncategorized)")
	cmd.Flags().StringVar(&state, "state", "", "filter by qBittorrent torrent state (case-insensitive)")
	return cmd
}

func (o *options) qbtCategoriesCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "categories",
		Short: "List qBittorrent categories (outputs JSON array)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			qbt, err := o.newQBittorrentClient(settings)
			if err != nil {
				return err
			}
			categories, err := qbt.Categories(cmd.Context())
			if err != nil {
				return err
			}
			out := make([]qbtCategoryOutput, 0, len(categories))
			for _, name := range slices.Sorted(maps.Keys(categories)) {
				out = append(out, qbtCategoryOutput{
					Name:                name,
					SavePath:            categories[name].SavePath,
					ManagedBySwarmfolio: name == settings.QBittorrent.Category,
				})
			}
			return writeJSON(o.stdout, out)
		},
	}
}

type preparedTorrent struct {
	mteamID      int64
	metainfo     []byte
	metainfoName string
	hashes       qbittorrent.InfoHashes
	comment      string
}

func (o *options) qbtAddCommand() *cobra.Command {
	var mteamIDs []int64
	var category, savePath, comment string
	var stopped bool
	cmd := &cobra.Command{
		Use:   "add [file|-]...",
		Short: "Add .torrent files or M-Team torrent IDs to qBittorrent (outputs JSON array)",
		RunE: func(cmd *cobra.Command, args []string) error {
			hasFiles := len(args) > 0
			hasMTeam := cmd.Flags().Changed("mteam")
			if hasFiles == hasMTeam {
				return errors.New("provide either torrent file path(s) (or -) or --mteam IDs")
			}
			if hasMTeam {
				if len(mteamIDs) == 0 {
					return errors.New("--mteam requires at least one positive ID")
				}
				if cmd.Flags().Changed("comment") {
					return errors.New("--comment cannot be combined with --mteam (comment is stamped with the M-Team ID)")
				}
				seenIDs := make(map[int64]bool, len(mteamIDs))
				for _, id := range mteamIDs {
					if id <= 0 {
						return fmt.Errorf("--mteam ID must be positive, got %d", id)
					}
					if seenIDs[id] {
						return fmt.Errorf("duplicate --mteam ID %d", id)
					}
					seenIDs[id] = true
				}
			} else {
				stdinCount := 0
				for _, arg := range args {
					if arg == "-" {
						stdinCount++
					}
				}
				if stdinCount > 1 {
					return errors.New("stdin (-) can only be specified once")
				}
			}
			if category != "" && strings.TrimSpace(category) != category {
				return errors.New("--category must be trimmed")
			}
			if savePath != "" && strings.TrimSpace(savePath) != savePath {
				return errors.New("--save-path must be trimmed")
			}

			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			if err := rejectManagedCategory(category, settings.QBittorrent.Category); err != nil {
				return err
			}

			qbt, err := o.newQBittorrentClient(settings)
			if err != nil {
				return err
			}
			storage, err := qbt.Storage(cmd.Context(), category, savePath)
			if err != nil {
				return err
			}
			existingTorrents, err := qbt.Torrents(cmd.Context(), true)
			if err != nil {
				return err
			}

			paths, err := qbittorrent.NewPathIndex(existingTorrents)
			if err != nil {
				return err
			}

			existingHashes := make(map[string]string, len(existingTorrents))
			existingMTeamIDs := make(map[int64]string)
			for _, t := range existingTorrents {
				existingHashes[strings.ToLower(t.Hash)] = t.Hash
				if id, ok := qbittorrent.ParseMTeamID(t.Comment); ok {
					existingMTeamIDs[id] = t.Hash
				}
			}

			prepared := make([]preparedTorrent, 0)
			if hasMTeam {
				for _, id := range mteamIDs {
					if hash, ok := existingMTeamIDs[id]; ok {
						return fmt.Errorf("M-Team torrent %d already exists in qBittorrent (%s)", id, shortHash(hash))
					}
				}
				mt, err := o.newMTeamClient(settings)
				if err != nil {
					return err
				}
				for _, id := range mteamIDs {
					raw, err := mt.Download(cmd.Context(), id)
					if err != nil {
						return err
					}
					stampedComment := strconv.FormatInt(id, 10)
					metainfo, hashes, err := qbittorrent.SetTorrentComment(raw, stampedComment)
					if err != nil {
						return err
					}
					if err := checkDuplicateHashes(hashes, existingHashes); err != nil {
						return err
					}
					prepared = append(prepared, preparedTorrent{
						mteamID:      id,
						metainfo:     metainfo,
						metainfoName: fmt.Sprintf("%d.torrent", id),
						hashes:       hashes,
						comment:      stampedComment,
					})
				}
			} else {
				stampComment := cmd.Flags().Changed("comment")
				for _, source := range args {
					metainfo, metainfoName, err := readMetainfoInput(cmd.InOrStdin(), source)
					if err != nil {
						return err
					}
					var hashes qbittorrent.InfoHashes
					if stampComment {
						metainfo, hashes, err = qbittorrent.SetTorrentComment(metainfo, comment)
					} else {
						hashes, err = qbittorrent.ExtractInfoHashes(metainfo)
					}
					if err != nil {
						return err
					}
					if err := checkDuplicateHashes(hashes, existingHashes); err != nil {
						return err
					}
					prepared = append(prepared, preparedTorrent{
						metainfo:     metainfo,
						metainfoName: metainfoName,
						hashes:       hashes,
						comment:      comment,
					})
				}
			}

			for _, item := range prepared {
				files, err := qbt.ParseMetadata(cmd.Context(), item.metainfo)
				if err != nil {
					return fmt.Errorf("parse %s: %w", item.metainfoName, err)
				}
				if conflict := paths.Reserve(storage, files, item.metainfoName); conflict != "" {
					return fmt.Errorf("%s: %s", item.metainfoName, conflict)
				}
			}

			autoTMM := savePath == "" && category != ""
			results := make([]qbtAddResult, 0, len(prepared))
			for _, item := range prepared {
				if err := qbt.Add(cmd.Context(), qbittorrent.AddRequest{
					Metainfo:     item.metainfo,
					MetainfoName: item.metainfoName,
					Category:     category,
					SavePath:     savePath,
					AutoTMM:      autoTMM,
					Stopped:      stopped,
				}); err != nil {
					addErr := fmt.Errorf("add %s: %w", item.metainfoName, err)
					if len(results) > 0 {
						return errors.Join(addErr, writeJSON(o.stdout, results))
					}
					return addErr
				}
				results = append(results, qbtAddResult{
					MTeamID:    item.mteamID,
					InfoHashV1: item.hashes.V1,
					InfoHashV2: item.hashes.V2,
					Category:   category,
					SavePath:   savePath,
					Comment:    item.comment,
					AutoTMM:    autoTMM,
					Stopped:    stopped,
				})
			}
			return writeJSON(o.stdout, results)
		},
	}
	cmd.Flags().Int64SliceVar(&mteamIDs, "mteam", nil, "M-Team torrent ID(s) to download, stamp comment, and add (repeatable or comma-separated)")
	cmd.Flags().StringVar(&category, "category", "", "existing qBittorrent category")
	cmd.Flags().StringVar(&savePath, "save-path", "", "explicit qBittorrent save path (disables autoTMM)")
	cmd.Flags().StringVar(&comment, "comment", "", "stamp torrent comment on local/stdin metainfo before adding")
	cmd.Flags().BoolVar(&stopped, "stopped", false, "add the torrent(s) in stopped state")
	return cmd
}

func checkDuplicateHashes(hashes qbittorrent.InfoHashes, seen map[string]string) error {
	for _, h := range []string{hashes.V1, hashes.V2} {
		key := strings.ToLower(h)
		if key == "" {
			continue
		}
		if existing, ok := seen[key]; ok {
			return fmt.Errorf("torrent already exists in qBittorrent or input batch (%s)", shortHash(existing))
		}
	}
	for _, h := range []string{hashes.V1, hashes.V2} {
		if h != "" {
			seen[strings.ToLower(h)] = h
		}
	}
	return nil
}

func rejectManagedCategory(category, managed string) error {
	if category != "" && category == managed {
		return fmt.Errorf("refusing to add torrent to Swarmfolio managed category %q (Swarmfolio automatically deletes torrents in that category)", managed)
	}
	return nil
}

func readMetainfoInput(stdin io.Reader, source string) ([]byte, string, error) {
	if source == "-" {
		data, err := io.ReadAll(io.LimitReader(stdin, maxMetainfoFileBytes+1))
		if err != nil {
			return nil, "", fmt.Errorf("read torrent from stdin: %w", err)
		}
		if len(data) > maxMetainfoFileBytes {
			return nil, "", errors.New("torrent metainfo exceeds 16 MiB limit")
		}
		return data, "stdin.torrent", nil
	}
	info, err := os.Stat(source)
	if err != nil {
		return nil, "", fmt.Errorf("stat %q: %w", source, err)
	}
	if info.Size() > maxMetainfoFileBytes {
		return nil, "", fmt.Errorf("torrent file %q exceeds 16 MiB limit", source)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return nil, "", fmt.Errorf("read %q: %w", source, err)
	}
	return data, filepath.Base(source), nil
}
