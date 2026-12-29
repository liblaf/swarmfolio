package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServiceInstallWritesUnitsAndEnablesTimer(t *testing.T) {
	t.Parallel()
	configDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "my apps", "swarmfolio")
	customCfg := filepath.Join(t.TempDir(), "my config", "100%$swarm.toml")
	if err := os.MkdirAll(filepath.Dir(customCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customCfg, []byte("[mteam]\napi-key = \"secret\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	var stdout, stderr bytes.Buffer
	cmd := newCommand(&options{
		stdout:        &stdout,
		stderr:        &stderr,
		goos:          "linux",
		executable:    func() (string, error) { return binPath, nil },
		userConfigDir: func() (string, error) { return configDir, nil },
		runCommand: func(_ context.Context, name string, args ...string) error {
			calls = append(calls, append([]string{name}, args...))
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", customCfg, "service", "install", "--interval", "10m"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("service install: %v", err)
	}

	servicePath := filepath.Join(configDir, "systemd", "user", systemdServiceName)
	timerPath := filepath.Join(configDir, "systemd", "user", systemdTimerName)
	serviceBytes, err := os.ReadFile(servicePath)
	if err != nil {
		t.Fatalf("read service unit: %v", err)
	}
	timerBytes, err := os.ReadFile(timerPath)
	if err != nil {
		t.Fatalf("read timer unit: %v", err)
	}

	quotedBin, err := systemdQuote(binPath)
	if err != nil {
		t.Fatal(err)
	}
	quotedCfg, err := systemdQuote(customCfg)
	if err != nil {
		t.Fatal(err)
	}
	wantExec := "ExecStart=" + quotedBin + " --config " + quotedCfg + " sync\n"
	if !strings.Contains(string(serviceBytes), wantExec) {
		t.Fatalf("service unit missing expected ExecStart:\ngot:\n%s\nwant substring:\n%s", serviceBytes, wantExec)
	}

	timerText := string(timerBytes)
	if !strings.Contains(timerText, "OnUnitActiveSec=10m\n") || !strings.Contains(timerText, "Unit=swarmfolio.service\n") {
		t.Fatalf("unexpected timer unit:\n%s", timerText)
	}

	wantCalls := [][]string{
		{"systemctl", "--user", "daemon-reload"},
		{"systemctl", "--user", "enable", "swarmfolio.timer"},
		{"systemctl", "--user", "restart", "swarmfolio.timer"},
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("systemctl calls = %v, want %v", calls, wantCalls)
	}
	for i := range wantCalls {
		if !slices.Equal(calls[i], wantCalls[i]) {
			t.Fatalf("call[%d] = %v, want %v", i, calls[i], wantCalls[i])
		}
	}
	if !strings.Contains(stdout.String(), "Enabled and started swarmfolio.timer (every 10m)") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestServiceInstallDefaultConfigAndReinstall(t *testing.T) {
	t.Parallel()
	configDir := t.TempDir()
	binPath := filepath.Join(t.TempDir(), "swarmfolio")
	cfgPath := filepath.Join(configDir, "liblaf", "swarmfolio", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("[mteam]\napi-key = \"secret\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runInstall := func(interval string) error {
		var stdout, stderr bytes.Buffer
		cmd := newCommand(&options{
			stdout:        &stdout,
			stderr:        &stderr,
			goos:          "linux",
			executable:    func() (string, error) { return binPath, nil },
			userConfigDir: func() (string, error) { return configDir, nil },
			runCommand:    func(context.Context, string, ...string) error { return nil },
		})
		cmd.SetArgs([]string{"service", "install", "--interval", interval})
		return cmd.Execute()
	}
	if err := runInstall("5m"); err != nil {
		t.Fatalf("first install: %v", err)
	}
	serviceBytes, err := os.ReadFile(filepath.Join(configDir, "systemd", "user", systemdServiceName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serviceBytes), "--config") || !strings.Contains(string(serviceBytes), " sync\n") {
		t.Fatalf("default install should not embed --config:\n%s", serviceBytes)
	}

	if err := runInstall("1h30m"); err != nil {
		t.Fatalf("second install: %v", err)
	}
	timerBytes, err := os.ReadFile(filepath.Join(configDir, "systemd", "user", systemdTimerName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(timerBytes), "OnUnitActiveSec=1h30m\n") {
		t.Fatalf("reinstall did not update interval:\n%s", timerBytes)
	}
}

func TestServiceInstallValidationAndErrors(t *testing.T) {
	t.Parallel()
	cfgPath := writeTestConfig(t, "https://mteam.test", "http://qb.test")
	binPath := filepath.Join(t.TempDir(), "swarmfolio")

	t.Run("rejects non-Linux OS", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd := newCommand(&options{stdout: &stdout, stderr: &stderr, goos: "darwin"})
		cmd.SetArgs([]string{"--config", cfgPath, "service", "install"})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "Linux") {
			t.Fatalf("expected Linux-only error, got %v", err)
		}
	})

	t.Run("rejects invalid intervals", func(t *testing.T) {
		for _, bad := range []string{"0s", "-5m", "500ms", "1.5s", "bogus"} {
			var stdout, stderr bytes.Buffer
			cmd := newCommand(&options{stdout: &stdout, stderr: &stderr, goos: "linux"})
			cmd.SetArgs([]string{"--config", cfgPath, "service", "install", "--interval", bad})
			if err := cmd.Execute(); err == nil {
				t.Errorf("expected error for --interval %q", bad)
			}
		}
	})

	t.Run("rejects missing default config before writing units", func(t *testing.T) {
		configDir := t.TempDir()
		var stdout, stderr bytes.Buffer
		cmd := newCommand(&options{
			stdout:        &stdout,
			stderr:        &stderr,
			goos:          "linux",
			executable:    func() (string, error) { return binPath, nil },
			userConfigDir: func() (string, error) { return configDir, nil },
			runCommand:    func(context.Context, string, ...string) error { return nil },
		})
		cmd.SetArgs([]string{"service", "install"})
		if err := cmd.Execute(); err == nil {
			t.Fatal("expected missing config error")
		}
		if _, err := os.Stat(filepath.Join(configDir, "systemd", "user", systemdServiceName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no unit file on missing config, stat err = %v", err)
		}
	})

	t.Run("propagates systemctl failure", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd := newCommand(&options{
			stdout:        &stdout,
			stderr:        &stderr,
			goos:          "linux",
			executable:    func() (string, error) { return binPath, nil },
			userConfigDir: func() (string, error) { return t.TempDir(), nil },
			runCommand: func(_ context.Context, _ string, args ...string) error {
				if slices.Contains(args, "enable") {
					return errors.New("dbus unavailable")
				}
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgPath, "service", "install"})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "dbus unavailable") {
			t.Fatalf("expected systemctl error, got %v", err)
		}
	})

	t.Run("systemdQuote escaping and duration formatting", func(t *testing.T) {
		for input, want := range map[string]string{
			"/usr/local/bin/swarmfolio": `/usr/local/bin/swarmfolio`,
			"/opt/my apps/swarmfolio":   `"/opt/my apps/swarmfolio"`,
			`/tmp/100%$a"b\c`:           `"/tmp/100%%$$a\"b\\c"`,
		} {
			got, err := systemdQuote(input)
			if err != nil || got != want {
				t.Errorf("systemdQuote(%q) = (%q, %v), want (%q, nil)", input, got, err, want)
			}
		}
		if _, err := systemdQuote("/tmp/bad\nbin"); err == nil {
			t.Fatal("expected control character error")
		}
		if got := formatSystemdDuration(24 * time.Hour); got != "24h" {
			t.Fatalf("formatSystemdDuration(24h) = %q, want 24h", got)
		}
		if got := formatSystemdDuration(5 * time.Minute); got != "5m" {
			t.Fatalf("formatSystemdDuration(5m) = %q, want 5m", got)
		}
		if got := formatSystemdDuration(time.Hour + 5*time.Second); got != "1h5s" {
			t.Fatalf("formatSystemdDuration(1h5s) = %q, want 1h5s", got)
		}
	})
}
