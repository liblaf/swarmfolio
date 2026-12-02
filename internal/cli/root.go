// Package cli defines the Swarmfolio command-line interface.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/liblaf/swarmfolio/assets"
	"github.com/liblaf/swarmfolio/internal/app"
	"github.com/liblaf/swarmfolio/internal/buildinfo"
	"github.com/liblaf/swarmfolio/internal/config"
	"github.com/liblaf/swarmfolio/internal/mteam"
	"github.com/liblaf/swarmfolio/internal/qbittorrent"
)

type options struct {
	configPath string
	stdout     io.Writer
	stderr     io.Writer
}

func New(stdout, stderr io.Writer) *cobra.Command {
	o := &options{stdout: stdout, stderr: stderr}
	cmd := &cobra.Command{
		Use:           "swarmfolio",
		Short:         "Stateless M-Team freeleech manager for qBittorrent",
		Version:       buildinfo.Current(),
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.PersistentFlags().StringVar(&o.configPath, "config", "", "configuration file path")
	cmd.AddCommand(
		o.planCommand(),
		o.runCommand(),
		o.configCommand(),
		o.completionCommand(cmd),
	)
	if runtime.GOOS == "linux" {
		cmd.AddCommand(o.systemdCommand())
	}
	return cmd
}

func (o *options) planCommand() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Print one read-only pass plan",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.execute(cmd.Context(), false, jsonOutput)
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write the report as JSON")
	return cmd
}

func (o *options) runCommand() *cobra.Command {
	var apply, jsonOutput bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Plan one pass, and optionally apply it to qBittorrent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.execute(cmd.Context(), apply, jsonOutput)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "apply deletions and additions to qBittorrent")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "write the report as JSON")
	return cmd
}

func (o *options) execute(ctx context.Context, apply, jsonOutput bool) error {
	settings, err := config.Load(o.configPath)
	if err != nil {
		return err
	}
	runner, err := newRunner(settings)
	if err != nil {
		return err
	}
	report, runErr := runner.Execute(ctx, apply)
	return writeOutcome(o.stdout, report, jsonOutput, runErr)
}

func newRunner(settings config.Settings) (app.Runner, error) {
	qbt, err := qbittorrent.New(qbittorrent.Config{
		BaseURL:    settings.QBittorrent.BaseURL,
		APIKey:     settings.QBittorrent.APIKey,
		HTTPClient: &http.Client{Timeout: settings.QBittorrent.Timeout},
	})
	if err != nil {
		return app.Runner{}, err
	}
	mt, err := mteam.NewClient(mteam.Config{
		BaseURL:    settings.MTeam.BaseURL,
		APIKey:     settings.MTeam.APIKey,
		Mode:       settings.MTeam.Mode,
		PageSize:   settings.MTeam.PageSize,
		Timezone:   settings.MTeam.Location.String(),
		HTTPClient: &http.Client{Timeout: settings.MTeam.Timeout},
	})
	if err != nil {
		return app.Runner{}, err
	}
	return app.Runner{Config: settings, QBittorrent: qbt, MTeam: mt}, nil
}

func writeOutcome(w io.Writer, report app.Report, jsonOutput bool, outcomeErr error) error {
	var writeErr error
	if jsonOutput {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		writeErr = enc.Encode(report)
	} else {
		writeErr = writeReport(w, report)
	}
	return errors.Join(outcomeErr, writeErr)
}

func (o *options) configCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Inspect or initialize configuration"}
	cmd.AddCommand(&cobra.Command{
		Use:   "path",
		Short: "Print the configuration path",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := o.resolveConfigPath()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(o.stdout, path)
			return err
		},
	})
	var force bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Write an example configuration",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := o.resolveConfigPath()
			if err != nil {
				return err
			}
			if err := writeFile(path, []byte(config.Example), 0o700, 0o600, force); err != nil {
				return err
			}
			_, err = fmt.Fprintf(o.stdout, "Wrote %s\n", path)
			return err
		},
	}
	initCmd.Flags().BoolVar(&force, "force", false, "overwrite an existing configuration")
	cmd.AddCommand(initCmd)
	return cmd
}

func (o *options) resolveConfigPath() (string, error) {
	if o.configPath != "" {
		return o.configPath, nil
	}
	return config.DefaultPath()
}

func (o *options) completionCommand(root *cobra.Command) *cobra.Command {
	cmd := &cobra.Command{Use: "completion", Short: "Generate shell completion"}
	cmd.AddCommand(&cobra.Command{
		Use:   "fish",
		Short: "Generate Fish shell completion",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return root.GenFishCompletion(o.stdout, true)
		},
	})
	return cmd
}

var systemdUnitNames = []string{"swarmfolio.service", "swarmfolio.timer"}

func (o *options) systemdCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "systemd", Short: "Print or install the user systemd units"}
	cmd.AddCommand(&cobra.Command{
		Use:       "print (service|timer)",
		Short:     "Print an embedded user unit",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"service", "timer"},
		RunE: func(_ *cobra.Command, args []string) error {
			if args[0] != "service" && args[0] != "timer" {
				return fmt.Errorf("unit must be service or timer, got %q", args[0])
			}
			data, err := assets.Files.ReadFile("systemd/swarmfolio." + args[0])
			if err != nil {
				return err
			}
			_, err = o.stdout.Write(data)
			return err
		},
	})
	var force bool
	install := &cobra.Command{
		Use:   "install",
		Short: "Install user units and enable the 5-minute timer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := systemdUserUnitDir()
			if err != nil {
				return err
			}
			for _, name := range systemdUnitNames {
				data, err := assets.Files.ReadFile("systemd/" + name)
				if err != nil {
					return err
				}
				if err := writeUnitFile(filepath.Join(dir, name), data, force); err != nil {
					return err
				}
			}
			if err := runSystemctl(cmd.Context(), o.stdout, o.stderr, "daemon-reload"); err != nil {
				return err
			}
			if err := runSystemctl(cmd.Context(), o.stdout, o.stderr, "enable", "--now", "swarmfolio.timer"); err != nil {
				return err
			}
			_, err = fmt.Fprintf(o.stdout, "Installed and enabled user timer in %s\n", dir)
			return err
		},
	}
	install.Flags().BoolVar(&force, "force", false, "replace existing unit files")
	cmd.AddCommand(install)
	cmd.AddCommand(&cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the installed user units",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := systemdUserUnitDir()
			if err != nil {
				return err
			}
			if _, statErr := os.Stat(filepath.Join(dir, "swarmfolio.timer")); statErr == nil {
				if err := runSystemctl(cmd.Context(), o.stdout, o.stderr, "disable", "--now", "swarmfolio.timer"); err != nil {
					return err
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return fmt.Errorf("stat swarmfolio.timer: %w", statErr)
			}
			for _, name := range systemdUnitNames {
				if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("remove %q: %w", name, err)
				}
			}
			if err := runSystemctl(cmd.Context(), o.stdout, o.stderr, "daemon-reload"); err != nil {
				return err
			}
			_, err = fmt.Fprintf(o.stdout, "Removed user units from %s\n", dir)
			return err
		},
	})
	return cmd
}

func systemdUserUnitDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}
	return filepath.Join(dir, "systemd", "user"), nil
}

func writeUnitFile(path string, data []byte, force bool) error {
	existing, err := os.ReadFile(path)
	if err == nil && bytes.Equal(existing, data) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %q: %w", path, err)
	}
	return writeFile(path, data, 0o755, 0o644, force)
}

func runSystemctl(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("systemctl --user %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func writeFile(path string, data []byte, dirMode, fileMode os.FileMode, force bool) error {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("create directory for %q: %w", path, err)
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if !force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	}
	file, err := os.OpenFile(path, flags, fileMode)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists (use --force to replace it)", path)
		}
		return fmt.Errorf("create %q: %w", path, err)
	}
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
