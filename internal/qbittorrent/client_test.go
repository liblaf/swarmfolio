package qbittorrent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testAPIKey = "qbt_0123456789abcdefghijklmnopqr"

func TestAPIKeyTorrents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got, want := request.Header.Get("Origin"), serverOrigin(request); got != want {
			t.Errorf("Origin = %q, want %q", got, want)
		}
		if got, want := request.Header.Get("Referer"), serverOrigin(request)+"/"; got != want {
			t.Errorf("Referer = %q, want %q", got, want)
		}
		if got, want := request.Header.Get("Authorization"), "Bearer "+testAPIKey; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		if request.URL.Path != "/api/v2/torrents/info" || request.URL.Query().Get("includeFiles") != "true" {
			t.Fatalf("unexpected path %s", request.URL.Path)
		}
		_, _ = io.WriteString(writer, `[{"hash":"abc","name":"Example","size":42,"downloaded":77,"uploaded":123,"amount_left":456,"progress":0.5,"ratio":1.2,"popularity":3.5,"availability":2.25,"seeding_time":61,"time_active":70,"added_on":100,"completion_on":200,"last_activity":300,"eta":400,"state":"downloading","dlspeed":2,"upspeed":3,"save_path":"/data","download_path":"/temp","files":[{"name":"dir/movie.mkv"}],"category":"swarmfolio","comment":"1303060","auto_tmm":true}]`)
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	torrents, err := client.Torrents(context.Background(), true)
	if err != nil {
		t.Fatalf("Torrents: %v", err)
	}
	if len(torrents) != 1 {
		t.Fatalf("torrent count = %d", len(torrents))
	}
	torrent := torrents[0]
	if torrent.Popularity != 3.5 || torrent.Availability != 2.25 || torrent.Comment != "1303060" {
		t.Fatalf("torrent fields = %#v", torrent)
	}
	if torrent.SavePath != "/data" || torrent.DownloadPath != "/temp" || len(torrent.Files) != 1 || torrent.Files[0] != "dir/movie.mkv" {
		t.Errorf("torrent paths = %#v", torrent)
	}
	if torrent.SeedingTime != 61*time.Second || torrent.ETASeconds != 400 {
		t.Errorf("durations = %s, %ds", torrent.SeedingTime, torrent.ETASeconds)
	}
	if !torrent.AddedOn.Equal(time.Unix(100, 0)) || !torrent.LastActivity.Equal(time.Unix(300, 0)) {
		t.Errorf("timestamps = %#v", torrent)
	}
}

func TestIsInfiniteETA(t *testing.T) {
	t.Parallel()
	if !IsInfiniteETA(-1) || !IsInfiniteETA(InfiniteETASeconds) {
		t.Fatal("expected -1 and InfiniteETASeconds to be infinite")
	}
	for _, finite := range []int64{0, 400, 802_580_623, 209_551_422_560} {
		if IsInfiniteETA(finite) {
			t.Errorf("IsInfiniteETA(%d) = true, want false", finite)
		}
	}
}

func TestParseMTeamID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		comment string
		want    int64
	}{
		{"123456", 123456},
		{"", 0},
		{"0", 0},
		{" 123", 0},
		{"mteam:123", 0},
		{"created", 0},
	} {
		got, ok := ParseMTeamID(tc.comment)
		if got != tc.want || ok != (tc.want > 0) {
			t.Errorf("ParseMTeamID(%q) = (%d, %t), want (%d, %t)", tc.comment, got, ok, tc.want, tc.want > 0)
		}
	}
}

func TestRequestWithoutAPIKeyOmitsAuthorization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, ok := request.Header["Authorization"]; ok {
			t.Errorf("Authorization header = %q, want absent", request.Header.Values("Authorization"))
		}
		_, _ = io.WriteString(writer, `[]`)
	}))
	defer server.Close()

	client, err := New(Config{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := client.Torrents(context.Background(), false); err != nil {
		t.Fatalf("Torrents: %v", err)
	}
}

func TestRejectsRedirectsWithoutChangingInjectedClient(t *testing.T) {
	var redirected bool
	sink := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		redirected = true
		_, _ = io.WriteString(writer, `[]`)
	}))
	defer sink.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, sink.URL+request.URL.Path, http.StatusFound)
	}))
	defer origin.Close()

	shared := &http.Client{}
	client, err := New(Config{BaseURL: origin.URL, APIKey: testAPIKey, HTTPClient: shared})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Torrents(context.Background(), false); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("Torrents redirect error = %v", err)
	}
	if redirected {
		t.Fatal("qBittorrent client followed redirect")
	}
}

func TestStorageAndFreeSpace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v2/torrents/categories":
			_, _ = io.WriteString(writer, `{"swarmfolio":{"savePath":".swarmfolio"},"Media":{"savePath":"/other","download_path":"/temp/swarmfolio"},"Media/TV":{"savePath":""}}`)
		case "/api/v2/app/preferences":
			_, _ = io.WriteString(writer, `{"preallocate_all":true,"save_path":"/data","temp_path_enabled":true,"temp_path":"/temp"}`)
		case "/api/v2/sync/maindata":
			_, _ = io.WriteString(writer, `{"server_state":{"free_space_on_disk":987654321}}`)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	storage, err := client.Storage(t.Context(), "swarmfolio", "")
	if err != nil || !storage.PreallocateAll || storage.SavePath != "/data/.swarmfolio" || storage.DownloadPath != "/temp/swarmfolio" {
		t.Fatalf("Storage = %#v, %v", storage, err)
	}
	tv, err := client.Storage(t.Context(), "Media/TV", "")
	if err != nil || tv.SavePath != "/other/TV" || tv.DownloadPath != storage.DownloadPath {
		t.Fatalf("inherited storage = %#v, %v", tv, err)
	}
	paths := make(PathIndex)
	if conflict := paths.Reserve(storage, []string{"show/episode"}, "first"); conflict != "" {
		t.Fatal(conflict)
	}
	if conflict := paths.Reserve(tv, []string{"show/episode"}, "second"); !strings.Contains(conflict, "/temp/swarmfolio/show/episode") {
		t.Fatalf("expected shared download path conflict, got %q", conflict)
	}
	if _, err := client.Storage(t.Context(), "missing", ""); err == nil {
		t.Fatal("Storage succeeded for missing category")
	}
	freeSpace, err := client.FreeSpace(context.Background())
	if err != nil || freeSpace != 987654321 {
		t.Fatalf("FreeSpace = %d, %v", freeSpace, err)
	}
}

func TestContentLayoutConflicts(t *testing.T) {
	for _, test := range []struct{ layout, parsed, existing string }{
		{"Original", "dir/file", "dir/file"},
		{"NoSubfolder", "dir/file", "file"},
		{"Subfolder", "archive.tar.gz", "archive/archive.tar.gz"},
		{"Subfolder", "movie.2026.mkv", "movie.2026/movie.2026.mkv"},
		{"Subfolder", ".hidden", ".hidden/.hidden"},
	} {
		paths, err := NewPathIndex([]Torrent{{Hash: "old", SavePath: "/other", DownloadPath: "/data", Files: []string{test.existing}}})
		if err != nil {
			t.Fatal(err)
		}
		storage := Storage{SavePath: "/data", layout: test.layout}
		if conflict := paths.Reserve(storage, []string{test.parsed}, "new"); !strings.Contains(conflict, "/data/"+test.existing) {
			t.Errorf("%s %q: unexpected conflict %q", test.layout, test.parsed, conflict)
		}
	}
}

func TestStorageRelativeInheritedDownloadPathAndWindowsPaths(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v2/torrents/categories":
			_, _ = io.WriteString(writer, `{"Media":{"savePath":"D:\\Media","download_path":"sub"},"Media/TV":{"savePath":""}}`)
		case "/api/v2/app/preferences":
			_, _ = io.WriteString(writer, `{"preallocate_all":false,"save_path":"C:\\Downloads","temp_path_enabled":true,"temp_path":"C:\\Temp"}`)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	tv, err := client.Storage(t.Context(), "Media/TV", "")
	if err != nil {
		t.Fatalf("Storage: %v", err)
	}
	if tv.SavePath != "D:/Media/TV" || tv.DownloadPath != "C:/Temp/sub" {
		t.Fatalf("Storage = %#v, want SavePath=D:/Media/TV DownloadPath=C:/Temp/sub", tv)
	}

	paths, err := NewPathIndex([]Torrent{{
		Hash:         "win",
		SavePath:     `D:\Media\TV`,
		DownloadPath: `C:\Temp\sub`,
		Files:        []string{`show\ep1.mkv`},
	}})
	if err != nil {
		t.Fatalf("NewPathIndex: %v", err)
	}
	if conflict := paths.Reserve(tv, []string{"show/ep1.mkv"}, "new"); !strings.Contains(conflict, "D:/Media/TV/show/ep1.mkv") {
		t.Fatalf("expected Windows path conflict, got %q", conflict)
	}
}

func TestUncategorizedStorage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/v2/app/preferences" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(writer, `{"preallocate_all":true,"save_path":"/default","temp_path":"/temp"}`)
	}))
	defer server.Close()

	storage, err := newTestClient(t, server.URL).Storage(t.Context(), "", "/custom")
	if err != nil || !storage.PreallocateAll || storage.SavePath != "/custom" || storage.DownloadPath != "" {
		t.Fatalf("Storage = %#v, %v", storage, err)
	}
}

func TestFreeSpaceRejectsMissingAndNegativeValues(t *testing.T) {
	for name, body := range map[string]string{
		"missing":  `{"server_state":{}}`,
		"negative": `{"server_state":{"free_space_on_disk":-1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(writer, body)
			}))
			defer server.Close()
			if _, err := newTestClient(t, server.URL).FreeSpace(context.Background()); err == nil {
				t.Fatal("FreeSpace succeeded unexpectedly")
			}
		})
	}
}

func TestMutations(t *testing.T) {
	requests := make(map[string]url.Values)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v2/torrents/add":
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				t.Fatal(err)
			}
			requests["add"] = request.MultipartForm.Value
			writer.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(writer, `{"added_torrent_ids":["abc"],"failure_count":0,"pending_count":0,"success_count":1}`)
		case "/api/v2/torrents/delete":
			if err := request.ParseForm(); err != nil {
				t.Fatal(err)
			}
			requests["delete"] = request.Form
			_, _ = io.WriteString(writer, "Ok.")
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	if err := client.Add(context.Background(), AddRequest{Metainfo: []byte("metainfo"), MetainfoName: "1.torrent", Category: "swarmfolio", AutoTMM: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := client.Delete(context.Background(), []string{"a", "b"}, true); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := requests["add"].Get("autoTMM"); got != "true" {
		t.Errorf("autoTMM = %q", got)
	}
	if got := requests["add"].Get("stopped"); got != "false" {
		t.Errorf("stopped = %q, want false", got)
	}
	if _, ok := requests["add"]["tags"]; ok {
		t.Errorf("unexpected tags field: %v", requests["add"]["tags"])
	}
	if got := requests["delete"].Get("hashes"); got != "a|b" {
		t.Errorf("delete hashes = %q", got)
	}
	if got := requests["delete"].Get("deleteFiles"); got != "true" {
		t.Errorf("deleteFiles = %q", got)
	}
}

func TestAddAcceptsPending202AndRejectsFailureCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"pending accepted", `{"added_torrent_ids":[],"failure_count":0,"pending_count":1,"success_count":0}`, false},
		{"failure count rejected", `{"added_torrent_ids":[],"failure_count":1,"pending_count":0,"success_count":1}`, true},
		{"all zero rejected", `{"added_torrent_ids":[],"failure_count":0,"pending_count":0,"success_count":0}`, true},
		{"empty body rejected", ``, true},
		{"fails text rejected", `Fails.`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			err := newTestClient(t, server.URL).Add(context.Background(), AddRequest{Metainfo: []byte("d4:infod4:name1:xee"), Category: "swarmfolio", AutoTMM: true})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Add() err = %v, wantErr = %t", err, tc.wantErr)
			}
		})
	}
}

func TestTorrentsRejectsIncompleteSchema(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"null array":         `null`,
		"missing comment":    `[{"hash":"abc","name":"x","size":1,"amount_left":0,"progress":1,"popularity":1,"availability":-1,"seeding_time":1,"added_on":1,"last_activity":1,"eta":8640000,"state":"uploading","category":"swarmfolio"}]`,
		"missing popularity": `[{"hash":"abc","name":"x","size":1,"amount_left":0,"progress":1,"availability":-1,"seeding_time":1,"added_on":1,"last_activity":1,"eta":8640000,"state":"uploading","category":"swarmfolio","comment":"1"}]`,
		"empty hash":         `[{"hash":"","name":"x","size":1,"amount_left":0,"progress":1,"popularity":1,"availability":-1,"seeding_time":1,"added_on":1,"last_activity":1,"eta":8640000,"state":"uploading","category":"swarmfolio","comment":"1"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			if _, err := newTestClient(t, server.URL).Torrents(context.Background(), false); err == nil {
				t.Fatalf("Torrents succeeded for %s", name)
			}
		})
	}
}

func TestNewRejectsInvalidBaseURL(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "ftp://localhost:8080", "http://localhost:8080?x=1", "http://localhost:8080?", "http://localhost:8080#frag"} {
		if _, err := New(Config{BaseURL: raw}); err == nil {
			t.Errorf("New(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestMutationsRejectBroadOrEmptyTargets(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "https://example.test")
	for _, hashes := range [][]string{nil, {}, {"all"}, {"safe", "bad|other"}} {
		if err := client.Delete(context.Background(), hashes, true); err == nil {
			t.Fatalf("Delete(%v) succeeded", hashes)
		}
	}
}

func TestCategoriesCreateAndAddOptions(t *testing.T) {
	t.Parallel()
	var addForm url.Values
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v2/torrents/categories":
			_, _ = io.WriteString(writer, `{"swarmfolio":{"savePath":"/data/sf"},"Anime":{"savePath":"/data/anime"}}`)
		case "/api/v2/torrents/add":
			if err := request.ParseMultipartForm(1 << 20); err != nil {
				t.Fatal(err)
			}
			addForm = request.MultipartForm.Value
			_, _ = io.WriteString(writer, "Ok.")
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	cats, err := client.Categories(context.Background())
	if err != nil {
		t.Fatalf("Categories: %v", err)
	}
	if len(cats) != 2 || cats["Anime"].SavePath != "/data/anime" || cats["swarmfolio"].SavePath != "/data/sf" {
		t.Fatalf("categories = %#v", cats)
	}
	if err := client.Add(context.Background(), AddRequest{
		Metainfo:     []byte("d4:infod4:name1:xee"),
		MetainfoName: "1.torrent",
		Category:     "Movie",
		SavePath:     "/custom",
		AutoTMM:      false,
		Stopped:      true,
	}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if addForm.Get("savepath") != "/custom" || addForm.Get("autoTMM") != "false" || addForm.Get("stopped") != "true" {
		t.Fatalf("addForm = %v", addForm)
	}
}

func newTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	client, err := New(Config{BaseURL: baseURL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func serverOrigin(request *http.Request) string { return "http://" + request.Host }
