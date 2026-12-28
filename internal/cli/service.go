package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/liblaf/swarmfolio/internal/config"
)

const (
	systemdServiceName = "swarmfolio.service"
	systemdTimerName   = "swarmfolio.timer"
)

func (o *options) serviceCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "service",
		Short: "Manage the Linux systemd user service and timer",
	}
	cmd.AddCommand(o.serviceInstallCommand())
	return cmd
}

func (o *options) serviceInstallCommand() *cobra.Command {
	var intervalRaw string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install and enable the systemd user service and timer",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.installService(cmd.Context(), intervalRaw)
		},
	}
	cmd.Flags().StringVar(&intervalRaw, "interval", "5m", "how often to run swarmfolio sync (systemd OnUnitActiveSec)")
	return cmd
}

func (o *options) installService(ctx context.Context, intervalRaw string) error {
	goos := o.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "linux" {
		return errors.New("systemd user service installation is only supported on Linux")
	}

	interval, err := config.ParseDuration(intervalRaw)
	if err != nil {
		return fmt.Errorf("--interval: %w", err)
	}
	if interval < time.Second || interval%time.Second != 0 {
		return errors.New("--interval must be at least 1s in whole seconds")
	}

	configDirFn := o.userConfigDir
	if configDirFn == nil {
		configDirFn = os.UserConfigDir
	}
	configDir, err := configDirFn()
	if err != nil {
		return fmt.Errorf("resolve user config directory: %w", err)
	}

	configPathToLoad := o.configPath
	if configPathToLoad == "" {
		configPathToLoad = filepath.Join(configDir, "swarmfolio", "config.toml")
	}
	if _, err := config.Load(configPathToLoad); err != nil {
		return err
	}

	var absConfig string
	if o.configPath != "" {
		absConfig, err = filepath.Abs(o.configPath)
		if err != nil {
			return fmt.Errorf("resolve config path %q: %w", o.configPath, err)
		}
	}

	execFn := o.executable
	if execFn == nil {
		execFn = os.Executable
	}
	binPath, err := execFn()
	if err != nil {
		return fmt.Errorf("resolve swarmfolio executable path: %w", err)
	}
	binPath, err = filepath.Abs(binPath)
	if err != nil {
		return fmt.Errorf("resolve swarmfolio executable path: %w", err)
	}

	intervalStr := formatSystemdDuration(interval)
	serviceUnit, err := renderSystemdService(binPath, absConfig)
	if err != nil {
		return err
	}
	timerUnit := renderSystemdTimer(intervalStr)

	runCmd := o.runCommand
	if runCmd == nil {
		if _, err := exec.LookPath("systemctl"); err != nil {
			return fmt.Errorf("systemctl not found in PATH: %w", err)
		}
		runCmd = runSystemCommand
	}

	unitDir := filepath.Join(configDir, "systemd", "user")
	servicePath := filepath.Join(unitDir, systemdServiceName)
	timerPath := filepath.Join(unitDir, systemdTimerName)

	if err := writeFile(servicePath, []byte(serviceUnit), 0o755, 0o644, true); err != nil {
		return err
	}
	if err := writeFile(timerPath, []byte(timerUnit), 0o755, 0o644, true); err != nil {
		return err
	}

	for _, args := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", systemdTimerName},
		{"--user", "restart", systemdTimerName},
	} {
		if err := runCmd(ctx, "systemctl", args...); err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(
		o.stdout,
		"Installed %s\nInstalled %s\nEnabled and started %s (every %s)\nHint: run `loginctl enable-linger \"$USER\"` if Swarmfolio must run while logged out.\n",
		servicePath,
		timerPath,
		systemdTimerName,
		intervalStr,
	)
	return err
}

func renderSystemdService(binPath, configPath string) (string, error) {
	quotedBin, err := systemdQuote(binPath)
	if err != nil {
		return "", fmt.Errorf("executable path: %w", err)
	}
	execParts := []string{quotedBin}
	if configPath != "" {
		quotedCfg, err := systemdQuote(configPath)
		if err != nil {
			return "", fmt.Errorf("config path: %w", err)
		}
		execParts = append(execParts, "--config", quotedCfg)
	}
	execParts = append(execParts, "sync")

	return fmt.Sprintf(`[Unit]
Description=Run Swarmfolio M-Team freeleech pass
Documentation=https://github.com/liblaf/swarmfolio
Wants=network-online.target
After=network-online.target

[Service]
Type=oneshot
ExecStart=%s
TimeoutStartSec=5m
`, strings.Join(execParts, " ")), nil
}

func renderSystemdTimer(interval string) string {
	return fmt.Sprintf(`[Unit]
Description=Run Swarmfolio every %s
Documentation=https://github.com/liblaf/swarmfolio

[Timer]
OnBootSec=1m
OnUnitActiveSec=%s
RandomizedDelaySec=10s
Unit=%s

[Install]
WantedBy=timers.target
`, interval, interval, systemdServiceName)
}

func systemdQuote(arg string) (string, error) {
	if strings.ContainsAny(arg, "\r\n\x00") {
		return "", fmt.Errorf("value %q contains invalid control characters", arg)
	}
	escaped := strings.ReplaceAll(arg, "%", "%%")
	escaped = strings.ReplaceAll(escaped, "$", "$$")
	needsQuote := escaped == ""
	for _, r := range escaped {
		if unicode.IsSpace(r) || r == '"' || r == '\'' || r == '\\' || r == ';' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return escaped, nil
	}
	escaped = strings.ReplaceAll(escaped, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`, nil
}

func formatSystemdDuration(d time.Duration) string {
	total := int64(d / time.Second)
	var b strings.Builder
	if hours := total / 3600; hours > 0 {
		fmt.Fprintf(&b, "%dh", hours)
		total %= 3600
	}
	if mins := total / 60; mins > 0 {
		fmt.Fprintf(&b, "%dm", mins)
		total %= 60
	}
	if total > 0 || b.Len() == 0 {
		fmt.Fprintf(&b, "%ds", total)
	}
	return b.String()
}

func runSystemCommand(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}
