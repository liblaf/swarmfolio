// Package cli defines the Swarmfolio command-line interface.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/liblaf/swarmfolio/internal/app"
	"github.com/liblaf/swarmfolio/internal/buildinfo"
	"github.com/liblaf/swarmfolio/internal/config"
	"github.com/liblaf/swarmfolio/internal/mteam"
	"github.com/liblaf/swarmfolio/internal/qbittorrent"
)

type options struct {
	configPath    string
	stdout        io.Writer
	stderr        io.Writer
	httpTransport http.RoundTripper
	goos          string
	executable    func() (string, error)
	userConfigDir func() (string, error)
	runCommand    func(ctx context.Context, name string, args ...string) error
}

func New(stdout, stderr io.Writer) *cobra.Command {
	return newCommand(&options{stdout: stdout, stderr: stderr})
}

func newCommand(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "swarmfolio",
		Short:         "Stateless M-Team freeleech manager and CLI for qBittorrent",
		Version:       buildinfo.Current(),
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	cmd.SetOut(o.stdout)
	cmd.SetErr(o.stderr)
	cmd.PersistentFlags().StringVar(&o.configPath, "config", "", "configuration file path")
	cmd.AddCommand(
		o.syncCommand(),
		o.mteamCommand(),
		o.qbtCommand(),
		o.serviceCommand(),
	)
	return cmd
}

func (o *options) syncCommand() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Run one stateless freeleech pass against qBittorrent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.execute(cmd.Context(), !dryRun)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "plan changes without modifying qBittorrent or downloading torrents")
	return cmd
}

func (o *options) execute(ctx context.Context, apply bool) error {
	settings, err := config.Load(o.configPath)
	if err != nil {
		return err
	}
	runner, err := o.newRunner(settings)
	if err != nil {
		return err
	}
	report, runErr := runner.Execute(ctx, apply)
	return errors.Join(runErr, writeReport(o.stdout, report))
}

func (o *options) newRunner(settings config.Settings) (app.Runner, error) {
	qbt, err := o.newQBittorrentClient(settings)
	if err != nil {
		return app.Runner{}, err
	}
	mt, err := o.newMTeamClient(settings)
	if err != nil {
		return app.Runner{}, err
	}
	return app.Runner{Config: settings, QBittorrent: qbt, MTeam: mt}, nil
}

func (o *options) newQBittorrentClient(settings config.Settings) (*qbittorrent.Client, error) {
	return qbittorrent.New(qbittorrent.Config{
		BaseURL:    settings.QBittorrent.BaseURL,
		APIKey:     settings.QBittorrent.APIKey,
		HTTPClient: &http.Client{Timeout: settings.QBittorrent.Timeout, Transport: o.httpTransport},
	})
}

func (o *options) newMTeamClient(settings config.Settings) (*mteam.Client, error) {
	return mteam.NewClient(mteam.Config{
		BaseURL:    settings.MTeam.BaseURL,
		APIKey:     settings.MTeam.APIKey,
		Mode:       settings.MTeam.Mode,
		PageSize:   settings.MTeam.PageSize,
		Timezone:   settings.MTeam.Location.String(),
		HTTPClient: &http.Client{Timeout: settings.MTeam.Timeout, Transport: o.httpTransport},
	})
}

func writeJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func writeFile(path string, data []byte, dirMode, fileMode os.FileMode, force bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create directory for %q: %w", path, err)
	}
	if !force {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%s already exists (use --force to replace it)", path)
			}
			return fmt.Errorf("create %q: %w", path, err)
		}
		if err := finishWrite(file, data, fileMode); err != nil {
			_ = os.Remove(path)
			return err
		}
		return nil
	}

	tmp, err := os.CreateTemp(dir, ".swarmfolio-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file for %q: %w", path, err)
	}
	tmpPath := tmp.Name()
	if err := finishWrite(tmp, data, fileMode); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace %q: %w", path, err)
	}
	return nil
}

func finishWrite(file *os.File, data []byte, fileMode os.FileMode) error {
	var chmodErr error
	if runtime.GOOS != "windows" {
		chmodErr = file.Chmod(fileMode)
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	return errors.Join(chmodErr, writeErr, closeErr)
}

func writeReport(w io.Writer, report app.Report) error {
	if report.Error != "" && report.RequiredFreeBytes == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "Mode: %s\n", report.Mode); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Disk: %s free; %s outstanding; %s available -> %s projected (reserve %s)\n",
		formatBytes(report.FreeSpaceBytes),
		formatBytes(report.OutstandingBytes),
		formatBytes(report.AvailableBytes),
		formatBytes(report.ProjectedAvailableBytes),
		formatBytes(report.RequiredFreeBytes),
	); err != nil {
		return err
	}
	for _, r := range report.Cleanups {
		if _, err := fmt.Fprintf(w, "%s cleanup: %s (%s, %s, pop %.2f, %s)\n", actionLabel(r.Applied), r.Name, shortHash(r.Hash), formatBytes(r.SizeBytes), r.Popularity, r.Reason); err != nil {
			return err
		}
	}
	for _, r := range report.Reclaims {
		if _, err := fmt.Fprintf(w, "%s reclaim: %s (%s, %s, pop %.2f, %s)\n", actionLabel(r.Applied), r.Name, shortHash(r.Hash), formatBytes(r.SizeBytes), r.Popularity, r.Reason); err != nil {
			return err
		}
	}
	for _, a := range report.Additions {
		if _, err := fmt.Fprintf(w, "%s add: %s [M-Team %d, %s, %dL/%dS, %dx, score %.2f]\n", actionLabel(a.Applied), a.Name, a.CandidateID, formatBytes(a.SizeBytes), a.Leechers, a.Seeders, a.UploadMultiplier, a.Score); err != nil {
			return err
		}
	}
	for _, s := range report.SkippedCandidates {
		if _, err := fmt.Fprintf(w, "Skipped M-Team %d: %s\n", s.CandidateID, s.Reason); err != nil {
			return err
		}
	}
	if report.Error == "" && len(report.Cleanups) == 0 && len(report.Reclaims) == 0 && len(report.Additions) == 0 {
		if _, err := fmt.Fprintln(w, "No changes."); err != nil {
			return err
		}
	}
	return nil
}

func actionLabel(applied bool) string {
	if applied {
		return "Applied"
	}
	return "Planned"
}

func formatBytes(b int64) string {
	negative := b < 0
	var mag uint64
	if negative {
		mag = uint64(-(b + 1)) + 1
	} else {
		mag = uint64(b)
	}
	const unit = 1024
	if mag < unit {
		if negative {
			return fmt.Sprintf("-%d B", mag)
		}
		return fmt.Sprintf("%d B", mag)
	}
	divisor, exp := uint64(unit), 0
	for v := mag / unit; v >= unit && exp < 5; v /= unit {
		divisor *= unit
		exp++
	}
	prefix := ""
	if negative {
		prefix = "-"
	}
	return fmt.Sprintf("%s%.1f %ciB", prefix, float64(mag)/float64(divisor), "KMGTPE"[exp])
}

func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}
