package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestParseMinimalConfigDefaults(t *testing.T) {
	t.Parallel()
	s, err := Parse([]byte("[mteam]\napi-key = \"secret\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.MTeam.BaseURL != "https://api.m-team.cc" || s.MTeam.Mode != "all" || s.MTeam.PageSize != 200 || s.MTeam.APIKey != "secret" || s.MTeam.Timeout != 30*time.Second {
		t.Fatalf("MTeam = %#v", s.MTeam)
	}
	if s.QBittorrent.BaseURL != "http://localhost:8080" || s.QBittorrent.Category != "swarmfolio" || s.QBittorrent.Timeout != 30*time.Second {
		t.Fatalf("QBittorrent = %#v", s.QBittorrent)
	}
	if s.Strategy.MinFreeBytes != 1<<40 || s.Strategy.FreeleechBuffer != time.Hour {
		t.Fatalf("Strategy = %#v", s.Strategy)
	}
	if s.Strategy.Cleanup.GracePeriod != 5*time.Minute {
		t.Fatalf("Cleanup = %#v", s.Strategy.Cleanup)
	}
	if s.Strategy.Add.MinSizeBytes != 1<<30 || s.Strategy.Add.MaxSizeBytes != 128<<30 {
		t.Fatalf("size bounds = [%d, %d]", s.Strategy.Add.MinSizeBytes, s.Strategy.Add.MaxSizeBytes)
	}
	if s.Strategy.Add.EstimatedDownloadRate != 12_500_000 {
		t.Fatalf("EstimatedDownloadRate = %d, want 12500000 (100 Mbps)", s.Strategy.Add.EstimatedDownloadRate)
	}
	if s.Strategy.Add.MinLeechersPerSeeder != 1.0 || s.Strategy.Add.MaxDownloading != 3 {
		t.Fatalf("Add = %#v", s.Strategy.Add)
	}
}

func TestParseFullConfigOverrides(t *testing.T) {
	t.Parallel()
	input := `
[mteam]
api-key = "mt-secret"
base-url = "https://mirror.m-team.cc/"
mode = "normal"
page-size = 100
timezone = "UTC"
timeout = "45s"

[qbittorrent]
base-url = "http://127.0.0.1:8081/"
api-key = "qb-secret"
category = "brush"
timeout = "2m"

[strategy]
min-free = "2 TiB"
freeleech-buffer = "30m"

[strategy.cleanup]
grace-period = "10m"

[strategy.add]
min-size = "2 GiB"
max-size = "64 GiB"
min-leechers-per-seeder = 1.5
estimated-download-rate = "200 Mbps"
max-downloading = 2
`
	s, err := Parse([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if s.MTeam.BaseURL != "https://mirror.m-team.cc" || s.MTeam.APIKey != "mt-secret" || s.MTeam.Mode != "normal" || s.MTeam.PageSize != 100 || s.MTeam.Location.String() != "UTC" || s.MTeam.Timeout != 45*time.Second {
		t.Fatalf("MTeam = %#v", s.MTeam)
	}
	if s.QBittorrent.BaseURL != "http://127.0.0.1:8081" || s.QBittorrent.APIKey != "qb-secret" || s.QBittorrent.Category != "brush" || s.QBittorrent.Timeout != 2*time.Minute {
		t.Fatalf("QBittorrent = %#v", s.QBittorrent)
	}
	if s.Strategy.MinFreeBytes != 2<<40 || s.Strategy.FreeleechBuffer != 30*time.Minute {
		t.Fatalf("Strategy = %#v", s.Strategy)
	}
	if s.Strategy.Cleanup.GracePeriod != 10*time.Minute {
		t.Fatalf("Cleanup = %#v", s.Strategy.Cleanup)
	}
	if s.Strategy.Add.MinSizeBytes != 2<<30 || s.Strategy.Add.MaxSizeBytes != 64<<30 || s.Strategy.Add.MinLeechersPerSeeder != 1.5 || s.Strategy.Add.EstimatedDownloadRate != 25_000_000 || s.Strategy.Add.MaxDownloading != 2 {
		t.Fatalf("Add = %#v", s.Strategy.Add)
	}
}

func TestParseRejectsUnknownFieldsAndBadValues(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]string{
		"missing api key":       `[mteam]`,
		"snake_case api key":    "[mteam]\napi_key = \"k\"\n",
		"snake_case base url":   "[mteam]\napi-key = \"k\"\nbase_url = \"https://api.m-team.cc\"\n",
		"legacy portfolio":      "[mteam]\napi-key = \"k\"\n[portfolio]\nminimum-free = \"1 TiB\"\n",
		"legacy policy":         "[mteam]\napi-key = \"k\"\n[policy]\nmin_size = \"1 GiB\"\n",
		"legacy http":           "[mteam]\napi-key = \"k\"\n[http]\ntimeout = \"30s\"\n",
		"whitespace api key":    "[mteam]\napi-key = \" secret \"\n",
		"whitespace qb key":     "[mteam]\napi-key = \"k\"\n[qbittorrent]\napi-key = \" bad \"\n",
		"empty timezone":        "[mteam]\napi-key = \"k\"\ntimezone = \"\"\n",
		"whitespace mode":       "[mteam]\napi-key = \"k\"\nmode = \" all\"\n",
		"force query url":       "[mteam]\napi-key = \"k\"\nbase-url = \"https://api.m-team.cc?\"\n",
		"zero mteam timeout":    "[mteam]\napi-key = \"k\"\ntimeout = \"0s\"\n",
		"zero qb timeout":       "[mteam]\napi-key = \"k\"\n[qbittorrent]\ntimeout = \"0s\"\n",
		"zero min free":         "[mteam]\napi-key = \"k\"\n[strategy]\nmin-free = \"0 B\"\n",
		"negative buffer":       "[mteam]\napi-key = \"k\"\n[strategy]\nfreeleech-buffer = \"-1m\"\n",
		"negative grace":        "[mteam]\napi-key = \"k\"\n[strategy.cleanup]\ngrace-period = \"-1m\"\n",
		"removed max idle":      "[mteam]\napi-key = \"k\"\n[strategy.cleanup]\nmax-idle = \"7d\"\n",
		"removed reclaim":       "[mteam]\napi-key = \"k\"\n[strategy.reclaim]\nmin-seeding-time = \"7d\"\n",
		"bad size range":        "[mteam]\napi-key = \"k\"\n[strategy.add]\nmin-size = \"10 GiB\"\nmax-size = \"5 GiB\"\n",
		"negative ratio":        "[mteam]\napi-key = \"k\"\n[strategy.add]\nmin-leechers-per-seeder = -0.1\n",
		"zero rate":             "[mteam]\napi-key = \"k\"\n[strategy.add]\nestimated-download-rate = \"0 Mbps\"\n",
		"removed max additions": "[mteam]\napi-key = \"k\"\n[strategy.add]\nmax-additions = 8\n",
		"zero max downloading":  "[mteam]\napi-key = \"k\"\n[strategy.add]\nmax-downloading = 0\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(input)); err == nil {
				t.Fatalf("Parse succeeded for %s", name)
			}
		})
	}
}

func TestParseRateAndDuration(t *testing.T) {
	t.Parallel()
	if got, err := ParseRate("100 Mbps"); err != nil || got != 12_500_000 {
		t.Fatalf("ParseRate(100 Mbps) = %d, %v", got, err)
	}
	if got, err := ParseRate("10 MiB/s"); err != nil || got != 10<<20 {
		t.Fatalf("ParseRate(10 MiB/s) = %d, %v", got, err)
	}
	if got, err := ParseDuration("7d"); err != nil || got != 7*24*time.Hour {
		t.Fatalf("ParseDuration(7d) = %s, %v", got, err)
	}
	if _, err := ParseDuration("999999999999d"); err == nil {
		t.Fatal("ParseDuration overflow unexpectedly succeeded")
	}
	if _, err := ParseBytes("999999999999 TiB"); err == nil {
		t.Fatal("ParseBytes overflow unexpectedly succeeded")
	}
	if _, err := ParseRate("999999999999 GiB/s"); err == nil {
		t.Fatal("ParseRate overflow unexpectedly succeeded")
	}
}

func TestLoadFromFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[mteam]\napi-key = \"secret\"\n[strategy]\nmin-free = \"2 TiB\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != path || got.Strategy.MinFreeBytes != 2<<40 {
		t.Fatalf("Load = %#v", got)
	}
}

func TestDefaultPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if got, want := DefaultPathIn(dir), filepath.Join(dir, "liblaf", "swarmfolio", "config.toml"); got != want {
		t.Fatalf("DefaultPathIn(%q) = %q, want %q", dir, got, want)
	}
	userConfigDir, err := os.UserConfigDir()
	if err != nil {
		t.Skipf("os.UserConfigDir unavailable: %v", err)
	}
	got, err := DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(userConfigDir, "liblaf", "swarmfolio", "config.toml")
	if got != want {
		t.Fatalf("DefaultPath() = %q, want %q", got, want)
	}
}

func TestLoadDefaultPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("XDG default path resolution test is Linux-specific")
	}

	t.Run("HOME fallback", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", "")

		wantPath := filepath.Join(home, ".config", "liblaf", "swarmfolio", "config.toml")
		if err := os.MkdirAll(filepath.Dir(wantPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(wantPath, []byte("[mteam]\napi-key = \"home-secret\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		got, err := Load("")
		if err != nil {
			t.Fatal(err)
		}
		if got.Path != wantPath || got.MTeam.APIKey != "home-secret" {
			t.Fatalf("Load(\"\") = %#v, want path %q", got, wantPath)
		}
	})

	t.Run("XDG_CONFIG_HOME override", func(t *testing.T) {
		xdg := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", xdg)

		wantPath := filepath.Join(xdg, "liblaf", "swarmfolio", "config.toml")
		if err := os.MkdirAll(filepath.Dir(wantPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(wantPath, []byte("[mteam]\napi-key = \"xdg-secret\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		got, err := Load("")
		if err != nil {
			t.Fatal(err)
		}
		if got.Path != wantPath || got.MTeam.APIKey != "xdg-secret" {
			t.Fatalf("Load(\"\") = %#v, want path %q", got, wantPath)
		}
	})
}
