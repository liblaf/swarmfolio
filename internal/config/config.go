// Package config loads and validates Swarmfolio's TOML configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const Example = `# Swarmfolio is stateless. qBittorrent and M-Team are its only sources of truth.
# Optional settings use the documented defaults; see README for overrides.

[mteam]
api-key = ""
`

type Settings struct {
	Path        string
	MTeam       MTeam
	QBittorrent QBittorrent
	Strategy    Strategy
}

type MTeam struct {
	BaseURL  string
	APIKey   string
	Mode     string
	PageSize int
	Location *time.Location
	Timeout  time.Duration
}

type QBittorrent struct {
	BaseURL  string
	APIKey   string
	Category string
	Timeout  time.Duration
}

type Strategy struct {
	MinFreeBytes    int64
	FreeleechBuffer time.Duration
	Cleanup         Cleanup
	Reclaim         Reclaim
	Add             Add
}

type Cleanup struct {
	GracePeriod time.Duration
	MaxIdle     time.Duration
}

type Reclaim struct {
	MinSeedingTime time.Duration
}

type Add struct {
	MinSizeBytes          int64
	MaxSizeBytes          int64
	MinLeechersPerSeeder  float64
	EstimatedDownloadRate int64 // Bytes per second.
	MaxAdditions          int
	MaxDownloading        int
}

type fileConfig struct {
	MTeam       fileMTeam       `toml:"mteam"`
	QBittorrent fileQBittorrent `toml:"qbittorrent"`
	Strategy    fileStrategy    `toml:"strategy"`
}

type fileMTeam struct {
	APIKey   *string `toml:"api-key"`
	BaseURL  *string `toml:"base-url"`
	Mode     *string `toml:"mode"`
	PageSize *int    `toml:"page-size"`
	Timezone *string `toml:"timezone"`
	Timeout  *string `toml:"timeout"`
}

type fileQBittorrent struct {
	BaseURL  *string `toml:"base-url"`
	APIKey   *string `toml:"api-key"`
	Category *string `toml:"category"`
	Timeout  *string `toml:"timeout"`
}

type fileStrategy struct {
	MinFree         *string     `toml:"min-free"`
	FreeleechBuffer *string     `toml:"freeleech-buffer"`
	Cleanup         fileCleanup `toml:"cleanup"`
	Reclaim         fileReclaim `toml:"reclaim"`
	Add             fileAdd     `toml:"add"`
}

type fileCleanup struct {
	GracePeriod *string `toml:"grace-period"`
	MaxIdle     *string `toml:"max-idle"`
}

type fileReclaim struct {
	MinSeedingTime *string `toml:"min-seeding-time"`
}

type fileAdd struct {
	MinSize               *string  `toml:"min-size"`
	MaxSize               *string  `toml:"max-size"`
	MinLeechersPerSeeder  *float64 `toml:"min-leechers-per-seeder"`
	EstimatedDownloadRate *string  `toml:"estimated-download-rate"`
	MaxAdditions          *int     `toml:"max-additions"`
	MaxDownloading        *int     `toml:"max-downloading"`
}

func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}
	return filepath.Join(dir, "swarmfolio", "config.toml"), nil
}

func Load(path string) (Settings, error) {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return Settings{}, err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, fmt.Errorf("read config %q: %w", path, err)
	}
	settings, err := Parse(data)
	if err != nil {
		return Settings{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	settings.Path = path
	return settings, nil
}

func Parse(data []byte) (Settings, error) {
	var raw fileConfig
	dec := toml.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return Settings{}, err
	}

	mteamTimeout, err := ParseDuration(strDefault(raw.MTeam.Timeout, "30s"))
	if err != nil {
		return Settings{}, fmt.Errorf("mteam.timeout: %w", err)
	}
	qbTimeout, err := ParseDuration(strDefault(raw.QBittorrent.Timeout, "30s"))
	if err != nil {
		return Settings{}, fmt.Errorf("qbittorrent.timeout: %w", err)
	}
	minFreeBytes, err := ParseBytes(strDefault(raw.Strategy.MinFree, "1 TiB"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.min-free: %w", err)
	}
	freeBuffer, err := ParseDuration(strDefault(raw.Strategy.FreeleechBuffer, "1h"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.freeleech-buffer: %w", err)
	}
	gracePeriod, err := ParseDuration(strDefault(raw.Strategy.Cleanup.GracePeriod, "5m"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.cleanup.grace-period: %w", err)
	}
	maxIdle, err := ParseDuration(strDefault(raw.Strategy.Cleanup.MaxIdle, "7d"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.cleanup.max-idle: %w", err)
	}
	minSeedingTime, err := ParseDuration(strDefault(raw.Strategy.Reclaim.MinSeedingTime, "7d"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.reclaim.min-seeding-time: %w", err)
	}
	minSizeBytes, err := ParseBytes(strDefault(raw.Strategy.Add.MinSize, "1 GiB"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.add.min-size: %w", err)
	}
	maxSizeBytes, err := ParseBytes(strDefault(raw.Strategy.Add.MaxSize, "128 GiB"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.add.max-size: %w", err)
	}
	estRate, err := ParseRate(strDefault(raw.Strategy.Add.EstimatedDownloadRate, "100 Mbps"))
	if err != nil {
		return Settings{}, fmt.Errorf("strategy.add.estimated-download-rate: %w", err)
	}

	zone := strDefault(raw.MTeam.Timezone, "Asia/Shanghai")
	if zone == "" || strings.TrimSpace(zone) != zone {
		return Settings{}, errors.New("mteam.timezone must be nonempty and trimmed")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return Settings{}, fmt.Errorf("mteam.timezone: %w", err)
	}

	settings := Settings{
		MTeam: MTeam{
			BaseURL:  strings.TrimRight(strDefault(raw.MTeam.BaseURL, "https://api.m-team.cc"), "/"),
			APIKey:   strDefault(raw.MTeam.APIKey, ""),
			Mode:     strDefault(raw.MTeam.Mode, "all"),
			PageSize: intDefault(raw.MTeam.PageSize, 200),
			Location: loc,
			Timeout:  mteamTimeout,
		},
		QBittorrent: QBittorrent{
			BaseURL:  strings.TrimRight(strDefault(raw.QBittorrent.BaseURL, "http://localhost:8080"), "/"),
			APIKey:   strDefault(raw.QBittorrent.APIKey, ""),
			Category: strDefault(raw.QBittorrent.Category, "swarmfolio"),
			Timeout:  qbTimeout,
		},
		Strategy: Strategy{
			MinFreeBytes:    minFreeBytes,
			FreeleechBuffer: freeBuffer,
			Cleanup: Cleanup{
				GracePeriod: gracePeriod,
				MaxIdle:     maxIdle,
			},
			Reclaim: Reclaim{
				MinSeedingTime: minSeedingTime,
			},
			Add: Add{
				MinSizeBytes:          minSizeBytes,
				MaxSizeBytes:          maxSizeBytes,
				MinLeechersPerSeeder:  floatDefault(raw.Strategy.Add.MinLeechersPerSeeder, 1.0),
				EstimatedDownloadRate: estRate,
				MaxAdditions:          intDefault(raw.Strategy.Add.MaxAdditions, 8),
				MaxDownloading:        intDefault(raw.Strategy.Add.MaxDownloading, 3),
			},
		},
	}
	if err := settings.validate(); err != nil {
		return Settings{}, err
	}
	return settings, nil
}

func (s Settings) validate() error {
	if err := validateURL("mteam.base-url", s.MTeam.BaseURL); err != nil {
		return err
	}
	if s.MTeam.APIKey == "" || strings.TrimSpace(s.MTeam.APIKey) != s.MTeam.APIKey {
		return errors.New("mteam.api-key must be nonempty and trimmed")
	}
	if s.MTeam.Mode == "" || strings.TrimSpace(s.MTeam.Mode) != s.MTeam.Mode {
		return errors.New("mteam.mode must be nonempty and trimmed")
	}
	if s.MTeam.PageSize < 1 || s.MTeam.PageSize > 200 {
		return errors.New("mteam.page-size must be between 1 and 200")
	}
	if s.MTeam.Timeout <= 0 {
		return errors.New("mteam.timeout must be positive")
	}
	if err := validateURL("qbittorrent.base-url", s.QBittorrent.BaseURL); err != nil {
		return err
	}
	if s.QBittorrent.APIKey != "" && strings.TrimSpace(s.QBittorrent.APIKey) != s.QBittorrent.APIKey {
		return errors.New("qbittorrent.api-key must be trimmed")
	}
	if s.QBittorrent.Category == "" || strings.TrimSpace(s.QBittorrent.Category) != s.QBittorrent.Category {
		return errors.New("qbittorrent.category must be nonempty and trimmed")
	}
	if s.QBittorrent.Timeout <= 0 {
		return errors.New("qbittorrent.timeout must be positive")
	}
	if s.Strategy.MinFreeBytes <= 0 {
		return errors.New("strategy.min-free must be positive")
	}
	if s.Strategy.FreeleechBuffer < 0 {
		return errors.New("strategy.freeleech-buffer must be non-negative")
	}
	if s.Strategy.Cleanup.GracePeriod < 0 {
		return errors.New("strategy.cleanup.grace-period must be non-negative")
	}
	if s.Strategy.Cleanup.MaxIdle <= 0 {
		return errors.New("strategy.cleanup.max-idle must be positive")
	}
	if s.Strategy.Reclaim.MinSeedingTime < 0 {
		return errors.New("strategy.reclaim.min-seeding-time must be non-negative")
	}
	if s.Strategy.Add.MinSizeBytes <= 0 || s.Strategy.Add.MaxSizeBytes < s.Strategy.Add.MinSizeBytes {
		return errors.New("strategy.add size bounds must satisfy 0 < min-size <= max-size")
	}
	if math.IsNaN(s.Strategy.Add.MinLeechersPerSeeder) || math.IsInf(s.Strategy.Add.MinLeechersPerSeeder, 0) || s.Strategy.Add.MinLeechersPerSeeder < 0 {
		return errors.New("strategy.add.min-leechers-per-seeder must be finite and non-negative")
	}
	if s.Strategy.Add.EstimatedDownloadRate <= 0 {
		return errors.New("strategy.add.estimated-download-rate must be positive")
	}
	if s.Strategy.Add.MaxAdditions < 1 {
		return errors.New("strategy.add.max-additions must be positive")
	}
	if s.Strategy.Add.MaxDownloading < 1 {
		return errors.New("strategy.add.max-downloading must be positive")
	}
	return nil
}

var (
	bytesPattern = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*(b|kb|mb|gb|tb|kib|mib|gib|tib)$`)
	ratePattern  = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*(bps|kbps|mbps|gbps|b/s|kb/s|mb/s|gb/s|kib/s|mib/s|gib/s)$`)
	daysPattern  = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)d$`)

	byteMultipliers = map[string]float64{
		"b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12,
		"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
	}
	rateMultipliers = map[string]float64{
		"bps": 1.0 / 8, "kbps": 1e3 / 8, "mbps": 1e6 / 8, "gbps": 1e9 / 8,
		"b/s": 1, "kb/s": 1e3, "mb/s": 1e6, "gb/s": 1e9,
		"kib/s": 1 << 10, "mib/s": 1 << 20, "gib/s": 1 << 30,
	}
)

// ParseBytes parses byte sizes such as "1 GiB", "128 GiB", or "1 TB".
func ParseBytes(value string) (int64, error) {
	m := bytesPattern.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return 0, fmt.Errorf("invalid byte size %q", value)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("invalid byte size %q: %w", value, err)
	}
	bytes := n * byteMultipliers[strings.ToLower(m[2])]
	if math.IsInf(bytes, 0) || bytes >= math.MaxInt64 {
		return 0, fmt.Errorf("byte size %q overflows int64", value)
	}
	return int64(math.Round(bytes)), nil
}

// ParseRate parses transfer rates such as "100 Mbps" or "12.5 MB/s" into bytes/sec.
func ParseRate(value string) (int64, error) {
	m := ratePattern.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return 0, fmt.Errorf("invalid transfer rate %q", value)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("invalid transfer rate %q: %w", value, err)
	}
	bps := n * rateMultipliers[strings.ToLower(m[2])]
	if math.IsInf(bps, 0) || bps >= math.MaxInt64 {
		return 0, fmt.Errorf("transfer rate %q overflows int64", value)
	}
	return int64(math.Round(bps)), nil
}

// ParseDuration parses Go durations plus day shorthand like "7d".
func ParseDuration(value string) (time.Duration, error) {
	trimmed := strings.TrimSpace(value)
	if m := daysPattern.FindStringSubmatch(trimmed); m != nil {
		days, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", value, err)
		}
		ns := days * float64(24*time.Hour)
		if math.IsInf(ns, 0) || ns >= math.MaxInt64 {
			return 0, fmt.Errorf("duration %q overflows int64", value)
		}
		return time.Duration(math.Round(ns)), nil
	}
	return time.ParseDuration(trimmed)
}

func validateURL(name, value string) error {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("%s must be an absolute HTTP(S) URL without query or fragment", name)
	}
	return nil
}

func strDefault(v *string, fallback string) string {
	if v == nil {
		return fallback
	}
	return *v
}

func intDefault(v *int, fallback int) int {
	if v == nil {
		return fallback
	}
	return *v
}

func floatDefault(v *float64, fallback float64) float64 {
	if v == nil {
		return fallback
	}
	return *v
}
