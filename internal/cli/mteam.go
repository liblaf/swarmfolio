package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/liblaf/swarmfolio/internal/config"
	"github.com/liblaf/swarmfolio/internal/mteam"
)

func (o *options) mteamCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mteam",
		Short: "Query M-Team API directly (raw JSON output)",
	}
	cmd.AddCommand(
		o.mteamSearchCommand(),
		o.mteamDetailCommand(),
		o.mteamFilesCommand(),
		o.mteamCommentsCommand(),
		o.mteamCategoriesCommand(),
		o.mteamDownloadCommand(),
		o.mteamAPICommand(),
	)
	return cmd
}

func (o *options) mteamSearchCommand() *cobra.Command {
	var mode, discount, sortField, sortDir string
	var categories []string
	var pages, pageSize int
	cmd := &cobra.Command{
		Use:   "search [keyword]...",
		Short: "Search or browse M-Team torrents (outputs raw JSON array)",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if pages < 1 {
				return fmt.Errorf("--pages must be positive, got %d", pages)
			}
			if pageSize < 1 || pageSize > 200 {
				return fmt.Errorf("--page-size must be in [1, 200], got %d", pageSize)
			}
			keywords := args
			if len(keywords) == 0 {
				keywords = []string{""}
			} else {
				for _, kw := range keywords {
					if strings.TrimSpace(kw) == "" {
						return errors.New("search keyword must not be blank")
					}
				}
			}
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			seen := make(map[int64]bool)
			results := make([]json.RawMessage, 0)
			for _, kw := range keywords {
				for page := 1; page <= pages; page++ {
					items, totalPages, err := mt.SearchRaw(cmd.Context(), mteam.KeywordSearchOptions{
						Keyword:       kw,
						Mode:          mode,
						Categories:    categories,
						Discount:      discount,
						SortField:     sortField,
						SortDirection: sortDir,
						PageNumber:    page,
						PageSize:      pageSize,
					})
					if err != nil {
						return err
					}
					for _, raw := range items {
						id, err := mteam.RawTorrentID(raw)
						if err != nil {
							return err
						}
						if seen[id] {
							continue
						}
						seen[id] = true
						results = append(results, raw)
					}
					if len(items) == 0 || (totalPages > 0 && int64(page) >= totalPages) || (totalPages == 0 && len(items) < pageSize) {
						break
					}
				}
			}
			return writeJSON(o.stdout, results)
		},
	}
	cmd.Flags().StringVar(&mode, "mode", "", "M-Team search mode (defaults to mteam.mode from config; e.g. normal, all, movie, tvshow)")
	cmd.Flags().StringSliceVar(&categories, "category", nil, "M-Team category IDs to filter by (repeatable or comma-separated)")
	cmd.Flags().StringVar(&discount, "discount", "", "M-Team discount filter (e.g. FREE, _2X_FREE)")
	cmd.Flags().StringVar(&sortField, "sort-field", "", "M-Team sort field (e.g. SEEDERS, LEECHERS, SIZE, CREATED_DATE)")
	cmd.Flags().StringVar(&sortDir, "sort-dir", "", "sort direction: ASC or DESC (requires --sort-field)")
	cmd.Flags().IntVar(&pages, "pages", 2, "maximum pages to fetch per keyword")
	cmd.Flags().IntVar(&pageSize, "page-size", 100, "results per page (1-200)")
	return cmd
}

func (o *options) mteamDetailCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "detail <id>...",
		Short: "Fetch raw M-Team detail JSON for one or more torrents (outputs JSON array)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ids, err := parsePositiveIDs(args)
			if err != nil {
				return err
			}
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			details := make([]json.RawMessage, 0, len(ids))
			for _, id := range ids {
				raw, err := mt.DetailRaw(cmd.Context(), id)
				if err != nil {
					return err
				}
				details = append(details, raw)
			}
			return writeJSON(o.stdout, details)
		},
	}
}

func (o *options) mteamFilesCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "files <id>...",
		Short: "Fetch raw M-Team file lists for one or more torrents (outputs JSON map keyed by ID)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ids, err := parsePositiveIDs(args)
			if err != nil {
				return err
			}
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			filesByID := make(map[string]json.RawMessage, len(ids))
			for _, id := range ids {
				raw, err := mt.FilesRaw(cmd.Context(), id)
				if err != nil {
					return err
				}
				filesByID[strconv.FormatInt(id, 10)] = raw
			}
			return writeJSON(o.stdout, filesByID)
		},
	}
}

func (o *options) mteamCommentsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "comments <id>...",
		Short: "Fetch raw M-Team comments for one or more torrents (outputs JSON map keyed by ID)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ids, err := parsePositiveIDs(args)
			if err != nil {
				return err
			}
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			commentsByID := make(map[string][]json.RawMessage, len(ids))
			for _, id := range ids {
				raw, err := mt.CommentsRaw(cmd.Context(), id)
				if err != nil {
					return err
				}
				commentsByID[strconv.FormatInt(id, 10)] = raw
			}
			return writeJSON(o.stdout, commentsByID)
		},
	}
}

func (o *options) mteamCategoriesCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "categories",
		Short: "Fetch raw M-Team category list JSON",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			raw, err := mt.CategoriesRaw(cmd.Context())
			if err != nil {
				return err
			}
			return writeJSON(o.stdout, raw)
		},
	}
}

func (o *options) mteamDownloadCommand() *cobra.Command {
	var outPath string
	var force bool
	cmd := &cobra.Command{
		Use:   "download <id>",
		Short: "Download a .torrent file from M-Team",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parsePositiveID(args[0])
			if err != nil {
				return err
			}
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			data, err := mt.Download(cmd.Context(), id)
			if err != nil {
				return err
			}
			if outPath == "" {
				outPath = fmt.Sprintf("%d.torrent", id)
			}
			if outPath == "-" {
				_, err = o.stdout.Write(data)
				return err
			}
			if err := writeFile(outPath, data, 0o755, 0o644, force); err != nil {
				return err
			}
			_, err = fmt.Fprintf(o.stdout, "Wrote %s (%s)\n", outPath, formatBytes(int64(len(data))))
			return err
		},
	}
	cmd.Flags().StringVarP(&outPath, "output", "o", "", "output file path (default <id>.torrent, or - for stdout)")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing output file")
	return cmd
}

func (o *options) mteamAPICommand() *cobra.Command {
	var body string
	var formPairs []string
	cmd := &cobra.Command{
		Use:   "api <endpoint>",
		Short: "Call any M-Team POST API endpoint and output its raw data JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			hasBody := cmd.Flags().Changed("body")
			hasForm := cmd.Flags().Changed("form")
			if hasBody && hasForm {
				return errors.New("use either --body or --form, not both")
			}
			settings, err := config.Load(o.configPath)
			if err != nil {
				return err
			}
			mt, err := o.newMTeamClient(settings)
			if err != nil {
				return err
			}
			var raw json.RawMessage
			if hasForm {
				form := make(url.Values, len(formPairs))
				for _, pair := range formPairs {
					k, v, ok := strings.Cut(pair, "=")
					if !ok || strings.TrimSpace(k) == "" {
						return fmt.Errorf("invalid --form entry %q (want key=value)", pair)
					}
					form.Add(k, v)
				}
				raw, err = mt.RawPostForm(cmd.Context(), args[0], form)
			} else {
				raw, err = mt.RawPost(cmd.Context(), args[0], []byte(body))
			}
			if err != nil {
				return err
			}
			return writeJSON(o.stdout, raw)
		},
	}
	cmd.Flags().StringVar(&body, "body", "{}", "raw JSON request body")
	cmd.Flags().StringArrayVar(&formPairs, "form", nil, "form field key=value (repeatable, sends application/x-www-form-urlencoded)")
	return cmd
}

func parsePositiveID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid M-Team torrent ID %q", raw)
	}
	return id, nil
}

func parsePositiveIDs(args []string) ([]int64, error) {
	ids := make([]int64, 0, len(args))
	seen := make(map[int64]bool, len(args))
	for _, raw := range args {
		id, err := parsePositiveID(raw)
		if err != nil {
			return nil, err
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}
