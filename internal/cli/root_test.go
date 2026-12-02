package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/liblaf/swarmfolio/internal/app"
)

func TestPlanAndRunJSONEndToEnd(t *testing.T) {
	t.Parallel()
	var added int
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/categories":
			io.WriteString(w, `{"swarmfolio":{"savePath":""}}`)
		case "/api/v2/torrents/info":
			io.WriteString(w, `[]`)
		case "/api/v2/sync/maindata":
			io.WriteString(w, `{"server_state":{"free_space_on_disk":2199023255552}}`)
		case "/api/v2/app/preferences":
			io.WriteString(w, `{"preallocate_all":true}`)
		case "/api/v2/torrents/add":
			added++
			io.WriteString(w, "Ok.")
		default:
			t.Fatalf("unexpected qB path %s", r.URL.Path)
		}
	}))
	defer qbServer.Close()

	mtServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/system/promotion/rules":
			io.WriteString(w, `{"code":0,"data":[]}`)
		case "/api/mall/getGlobalFreeSingleListV2":
			io.WriteString(w, `{"code":0,"data":{"normalList":[],"adultList":[]}}`)
		case "/api/torrent/search":
			io.WriteString(w, `{"code":0,"data":{"data":[{"id":77,"name":"Hot.Release","size":10737418240,"createdDate":"2026-12-02 00:00:00","status":{"discount":"FREE","discountEndTime":null,"seeders":2,"leechers":8}}]}}`)
		default:
			t.Fatalf("unexpected M-Team path %s", r.URL.Path)
		}
	}))
	defer mtServer.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfgBody := "[mteam]\napi-key = \"secret\"\nbase-url = \"" + mtServer.URL + "\"\n[qbittorrent]\nbase-url = \"" + qbServer.URL + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	cmd := New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "plan", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("plan failed: %v (stderr=%s)", err, stderr.String())
	}
	var report app.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout.String())
	}
	if report.Mode != "plan" || len(report.Additions) != 1 || report.Additions[0].CandidateID != 77 || added != 0 {
		t.Fatalf("report = %#v, added = %d", report, added)
	}

	// Text mode error before planning must not duplicate the error on stdout.
	badCfg := filepath.Join(t.TempDir(), "bad.toml")
	if err := os.WriteFile(badCfg, []byte("[mteam]\napi-key = \"secret\"\nbase-url = \""+mtServer.URL+"\"\n[qbittorrent]\nbase-url = \""+qbServer.URL+"\"\ncategory = \"missing\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", badCfg, "plan"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), `category "missing"`) {
		t.Fatalf("expected missing category error, got %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on early text error, got %q", stdout.String())
	}
}

func TestConfigInitAndSystemdPrint(t *testing.T) {
	t.Parallel()
	cfgPath := filepath.Join(t.TempDir(), "swarmfolio", "config.toml")
	var stdout, stderr bytes.Buffer
	cmd := New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "config", "init"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), cfgPath) {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if runtime.GOOS == "linux" {
		stdout.Reset()
		cmd = New(&stdout, &stderr)
		cmd.SetArgs([]string{"systemd", "print", "timer"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout.String(), "OnUnitActiveSec=5m") {
			t.Fatalf("timer = %q", stdout.String())
		}
		stdout.Reset()
		cmd = New(&stdout, &stderr)
		cmd.SetArgs([]string{"systemd", "print", "invalid"})
		if err := cmd.Execute(); err == nil {
			t.Fatal("expected error for invalid systemd unit")
		}
	}

	// config path, config init --force, and completion fish.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "config", "path"})
	if err := cmd.Execute(); err != nil || strings.TrimSpace(stdout.String()) != cfgPath {
		t.Fatalf("config path: stdout=%q err=%v", stdout.String(), err)
	}
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "config", "init"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected config init without --force to fail on existing file")
	}
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "config", "init", "--force"})
	if runtime.GOOS != "windows" {
		if err := os.Chmod(cfgPath, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.Execute(); err != nil {
		t.Fatalf("config init --force: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("config mode after --force = %04o, want 0600", got)
		}
	}
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"completion", "fish"})
	if err := cmd.Execute(); err != nil || !strings.Contains(stdout.String(), "swarmfolio") {
		t.Fatalf("completion fish: err=%v len=%d", err, stdout.Len())
	}
}

func TestWriteReportAndFormatBytes(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	report := app.Report{
		Mode:                    "apply",
		FreeSpaceBytes:          2 << 40,
		OutstandingBytes:        512 << 20,
		AvailableBytes:          -1024,
		ProjectedAvailableBytes: 1 << 40,
		RequiredFreeBytes:       1 << 40,
		Cleanups:                []app.RemovalReport{{Hash: "0123456789abcdef", Name: "bad", SizeBytes: 1 << 30, Popularity: 0.2, Reason: "stalled", Applied: true}},
		Reclaims:                []app.RemovalReport{{Hash: "short", Name: "old", SizeBytes: 2 << 30, Popularity: 1.5, Reason: "reclaim", Applied: true}},
		Additions:               []app.AdditionReport{{CandidateID: 99, Name: "hot", SizeBytes: 5 << 30, Seeders: 2, Leechers: 20, UploadMultiplier: 2, Score: 13.33, Applied: true}},
		SkippedCandidates:       []app.SkippedCandidate{{CandidateID: 100, Reason: "daily limit"}},
	}
	if err := writeReport(&buf, report); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Mode: apply",
		"-1.0 KiB available",
		"Applied cleanup: bad (0123456789ab, 1.0 GiB, pop 0.20, stalled)",
		"Applied reclaim: old (short, 2.0 GiB, pop 1.50, reclaim)",
		"Applied add: hot [M-Team 99, 5.0 GiB, 20L/2S, 2x, score 13.33]",
		"Skipped M-Team 100: daily limit",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if got := formatBytes(math.MinInt64); got != "-8.0 EiB" {
		t.Errorf("formatBytes(MinInt64) = %q, want -8.0 EiB", got)
	}
	if got := formatBytes(-512); got != "-512 B" {
		t.Errorf("formatBytes(-512) = %q, want -512 B", got)
	}
	if got := formatBytes(0); got != "0 B" {
		t.Errorf("formatBytes(0) = %q, want 0 B", got)
	}
}
