package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/liblaf/swarmfolio/internal/qbittorrent"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMTeamRawJSONCommands(t *testing.T) {
	t.Parallel()
	var categoryHits int
	mtServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/torrent/search":
			var req struct {
				Keyword       string   `json:"keyword"`
				Mode          string   `json:"mode"`
				Categories    []string `json:"categories"`
				Discount      string   `json:"discount"`
				SortField     string   `json:"sortField"`
				SortDirection string   `json:"sortDirection"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.Mode != "normal" || req.Discount != "FREE" || len(req.Categories) != 1 || req.Categories[0] != "453" || req.SortField != "SEEDERS" || req.SortDirection != "DESC" {
				t.Fatalf("unexpected search req: %#v", req)
			}
			switch req.Keyword {
			case "kw1":
				_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":1,"data":[{"id":"10","name":"First","standard":"1","videoCodec":"16","status":{"discount":"NORMAL","promotionRule":{"discount":"FREE"}}},{"id":"20","name":"Second","status":{"discount":"PERCENT_50"}}]}}`)
			case "kw2":
				// Duplicate id=20 must deduplicate while preserving first-seen order.
				_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":1,"data":[{"id":"20","name":"Second","status":{"discount":"PERCENT_50"}}]}}`)
			case "":
				_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":1,"data":[{"id":"30","name":"Browse","status":{"discount":"FREE"}}]}}`)
			default:
				t.Fatalf("unexpected keyword %q", req.Keyword)
			}
		case "/api/torrent/categoryList":
			categoryHits++
			_, _ = io.WriteString(w, `{"code":0,"data":{"list":[{"id":"449","parent":null,"nameEng":"Anime","nameChs":"動漫"}]}}`)
		case "/api/torrent/detail":
			_ = r.ParseForm()
			id := r.FormValue("id")
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"`+id+`","name":"Detail-`+id+`","videoCodec":"16","mediainfo":"General & Format","status":{"discount":"PERCENT_50","promotionRule":{"discount":"FREE"}}}}`)
		case "/api/torrent/files":
			_ = r.ParseForm()
			id := r.FormValue("id")
			_, _ = io.WriteString(w, `{"code":0,"data":[{"name":"`+id+`-E01.mkv","size":"4500"}]}`)
		case "/api/comment/fetchList":
			var req struct {
				RelationID string `json:"relationId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":1,"data":[{"id":"99","text":"Comment for `+req.RelationID+`"}]}}`)
		case "/api/system/promotion/rules":
			_, _ = io.WriteString(w, `{"code":0,"data":[{"id":"42","discount":"FREE"}]}`)
		default:
			t.Fatalf("unexpected M-Team path %s", r.URL.Path)
		}
	}))
	defer mtServer.Close()

	cfgPath := writeTestConfig(t, mtServer.URL, "http://127.0.0.1:1")

	// 1. mteam search outputs raw JSON by default, deduplicating in first-seen order.
	var stdout, stderr bytes.Buffer
	cmd := New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "search", "kw1", "kw2", "--mode", "normal", "--category", "453", "--discount", "FREE", "--sort-field", "SEEDERS", "--sort-dir", "DESC"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mteam search: %v", err)
	}
	var searchItems []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &searchItems); err != nil {
		t.Fatalf("decode search JSON: %v\n%s", err, stdout.String())
	}
	if len(searchItems) != 2 || searchItems[0]["id"] != "10" || searchItems[0]["videoCodec"] != "16" || searchItems[1]["id"] != "20" {
		t.Fatalf("searchItems = %#v", searchItems)
	}

	// Keyword-free browse search works.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "search", "--mode", "normal", "--category", "453", "--discount", "FREE", "--sort-field", "SEEDERS", "--sort-dir", "DESC"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mteam browse search: %v", err)
	}
	if !strings.Contains(stdout.String(), `"id": "30"`) {
		t.Fatalf("browse search = %s", stdout.String())
	}

	// 2. mteam detail outputs raw JSON array without extra categoryList calls, deduplicates IDs, and skips HTML escaping.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "detail", "20", "10", "20"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mteam detail: %v", err)
	}
	if categoryHits != 0 {
		t.Fatalf("mteam detail should not call categoryList, got %d hits", categoryHits)
	}
	if !strings.Contains(stdout.String(), "General & Format") {
		t.Fatalf("expected unescaped & in raw JSON output:\n%s", stdout.String())
	}
	var details []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &details); err != nil || len(details) != 2 || details[0]["id"] != "20" || details[1]["id"] != "10" {
		t.Fatalf("details = %#v, err = %v", details, err)
	}

	// 3. mteam files supports multiple IDs, returning map keyed by ID.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "files", "10", "20"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mteam files: %v", err)
	}
	var filesByID map[string][]map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &filesByID); err != nil || len(filesByID) != 2 || filesByID["10"][0]["name"] != "10-E01.mkv" || filesByID["20"][0]["name"] != "20-E01.mkv" {
		t.Fatalf("filesByID = %#v, err = %v", filesByID, err)
	}

	// 4. mteam comments supports multiple IDs, returning map keyed by ID.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "comments", "10", "20"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mteam comments: %v", err)
	}
	var commentsByID map[string][]map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &commentsByID); err != nil || len(commentsByID) != 2 || commentsByID["20"][0]["text"] != "Comment for 20" {
		t.Fatalf("commentsByID = %#v, err = %v", commentsByID, err)
	}

	// 5. mteam categories returns raw category payload.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "categories"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mteam categories: %v", err)
	}
	if !strings.Contains(stdout.String(), `"nameEng": "Anime"`) {
		t.Fatalf("categories = %s", stdout.String())
	}

	// 6. mteam api supports JSON body, --form, and refuses genDlToken.
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "api", "/api/system/promotion/rules"})
	if err := cmd.Execute(); err != nil || !strings.Contains(stdout.String(), `"discount": "FREE"`) {
		t.Fatalf("mteam api JSON: stdout=%q err=%v", stdout.String(), err)
	}
	stdout.Reset()
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "api", "/api/torrent/detail", "--form", "id=20"})
	if err := cmd.Execute(); err != nil || !strings.Contains(stdout.String(), `"Detail-20"`) {
		t.Fatalf("mteam api form: stdout=%q err=%v", stdout.String(), err)
	}
	cmd = New(&stdout, &stderr)
	cmd.SetArgs([]string{"--config", cfgPath, "mteam", "api", "/api/torrent/genDlToken", "--form", "id=20"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "genDlToken") {
		t.Fatalf("expected genDlToken refusal, got %v", err)
	}
}

func TestMTeamDownloadAndQBTCommands(t *testing.T) {
	t.Parallel()
	const (
		sampleTorrent1 = "d8:announce1:a4:infod4:name5:test1ee"
		sampleTorrent2 = "d8:announce1:a4:infod4:name5:test2ee"
	)
	wantHashes1, err := qbittorrent.ExtractInfoHashes([]byte(sampleTorrent1))
	if err != nil {
		t.Fatal(err)
	}
	wantHashes2, err := qbittorrent.ExtractInfoHashes([]byte(sampleTorrent2))
	if err != nil {
		t.Fatal(err)
	}

	var downloadCalls int
	var addedTorrents []struct {
		category string
		savePath string
		autoTMM  string
		stopped  string
		metainfo []byte
	}
	existingTorrentsJSON := `[]`
	existingCategoriesJSON := `{"swarmfolio":{"savePath":"/data/sf"},"Anime":{"savePath":"/data/anime"},"Movie":{"savePath":"/data/movies"}}`
	failSecondAdd := false

	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp := func(status int, body string) *http.Response {
			return &http.Response{
				StatusCode: status,
				Status:     http.StatusText(status),
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}
		}
		switch r.URL.Host {
		case "mteam.test":
			if r.URL.Path == "/api/torrent/genDlToken" {
				downloadCalls++
				id := r.URL.Query().Get("id")
				return resp(http.StatusOK, `{"code":0,"data":"https://dl.mteam.test/`+id+`?token=secret"}`), nil
			}
			t.Fatalf("unexpected mteam path %s", r.URL.Path)
		case "dl.mteam.test":
			if r.URL.Path == "/1240595" {
				return resp(http.StatusOK, sampleTorrent2), nil
			}
			return resp(http.StatusOK, sampleTorrent1), nil
		case "qb.test":
			switch r.URL.Path {
			case "/api/v2/torrents/categories":
				return resp(http.StatusOK, existingCategoriesJSON), nil
			case "/api/v2/torrents/info":
				return resp(http.StatusOK, existingTorrentsJSON), nil
			case "/api/v2/app/preferences":
				return resp(http.StatusOK, `{"preallocate_all":false,"save_path":"/data"}`), nil
			case "/api/v2/torrents/parseMetadata", "/api/v2/torrents/add":
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Fatal(err)
				}
				f, _, err := r.FormFile("torrents")
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(f)
				_ = f.Close()
				if r.URL.Path == "/api/v2/torrents/parseMetadata" {
					if bytes.Contains(raw, []byte("test2")) {
						return resp(http.StatusOK, `[{"info":{"files":[{"path":"test2"}]}}]`), nil
					}
					return resp(http.StatusOK, `[{"info":{"files":[{"path":"test1"}]}}]`), nil
				}
				if failSecondAdd && bytes.Contains(raw, []byte("test2")) {
					return resp(http.StatusInternalServerError, "boom"), nil
				}
				addedTorrents = append(addedTorrents, struct {
					category string
					savePath string
					autoTMM  string
					stopped  string
					metainfo []byte
				}{
					category: r.FormValue("category"),
					savePath: r.FormValue("savepath"),
					autoTMM:  r.FormValue("autoTMM"),
					stopped:  r.FormValue("stopped"),
					metainfo: raw,
				})
				return resp(http.StatusOK, "Ok."), nil
			default:
				t.Fatalf("unexpected qb path %s", r.URL.Path)
			}
		default:
			t.Fatalf("unexpected host %s", r.URL.Host)
		}
		return nil, nil
	})

	cfgPath := writeTestConfig(t, "https://mteam.test", "http://qb.test")
	runCLI := func(stdin io.Reader, args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		cmd := newCommand(&options{stdout: &stdout, stderr: &stderr, httpTransport: transport})
		if stdin != nil {
			cmd.SetIn(stdin)
		}
		cmd.SetArgs(append([]string{"--config", cfgPath}, args...))
		err := cmd.Execute()
		return stdout.String(), err
	}

	// 1. mteam download to file and stdout.
	outFile := filepath.Join(t.TempDir(), "hei2.torrent")
	if _, err := runCLI(nil, "mteam", "download", "1240594", "-o", outFile); err != nil {
		t.Fatalf("mteam download: %v", err)
	}
	gotBytes, err := os.ReadFile(outFile)
	if err != nil || string(gotBytes) != sampleTorrent1 {
		t.Fatalf("downloaded file = %q, err = %v", gotBytes, err)
	}
	if _, err := runCLI(nil, "mteam", "download", "1240594", "-o", outFile); err == nil {
		t.Fatal("expected overwrite refusal without --force")
	}
	if _, err := runCLI(nil, "mteam", "download", "1240594", "-o", outFile, "--force"); err != nil {
		t.Fatalf("mteam download --force: %v", err)
	}
	if out, err := runCLI(nil, "mteam", "download", "1240594", "-o", "-"); err != nil || out != sampleTorrent1 {
		t.Fatalf("download to stdout = %q, err = %v", out, err)
	}

	// 2. qbt categories outputs JSON directly and flags swarmfolio as managed.
	out, err := runCLI(nil, "qbt", "categories")
	if err != nil {
		t.Fatalf("qbt categories: %v", err)
	}
	var qbtCats []qbtCategoryOutput
	if err := json.Unmarshal([]byte(out), &qbtCats); err != nil || len(qbtCats) != 3 || !qbtCats[2].ManagedBySwarmfolio {
		t.Fatalf("qbt categories = %#v, err = %v", qbtCats, err)
	}

	// 3. qbt list outputs JSON directly with --category and --state filters.
	existingTorrentsJSON = `[
		{"hash":"aaaa111122223333","name":"Anime.Show","size":1048576,"amount_left":0,"progress":1,"popularity":1,"availability":1,"seeding_time":60,"added_on":1700000000,"last_activity":1700000060,"eta":0,"state":"uploading","category":"Anime","comment":"688185"},
		{"hash":"bbbb111122223333","name":"Free.Seed","size":2097152,"amount_left":1024,"progress":0.5,"popularity":0,"availability":1,"seeding_time":0,"added_on":1700000000,"last_activity":1700000000,"eta":30,"state":"downloading","category":"swarmfolio","comment":"111"}
	]`
	out, err = runCLI(nil, "qbt", "list", "--category", "Anime", "--state", "UPLOADING")
	if err != nil {
		t.Fatalf("qbt list: %v", err)
	}
	var listed []qbtTorrentOutput
	if err := json.Unmarshal([]byte(out), &listed); err != nil || len(listed) != 1 || listed[0].MTeamID != 688185 {
		t.Fatalf("qbt list = %#v, err = %v", listed, err)
	}

	// 4. Refuse incomplete file lists or invalid categories before downloading.
	dlBefore := downloadCalls
	if _, err := runCLI(nil, "qbt", "add", "--mteam", "1240594", "--category", "Anime"); err == nil || !strings.Contains(err.Error(), "file paths") {
		t.Fatalf("expected missing file list error, got %v", err)
	}
	existingTorrentsJSON = `[]`
	if _, err := runCLI(nil, "qbt", "add", "--mteam", "1240594", "--category", "swarmfolio"); err == nil || !strings.Contains(err.Error(), "managed category") {
		t.Fatalf("expected managed category refusal, got %v", err)
	}
	if _, err := runCLI(nil, "qbt", "add", "--mteam", "1240594", "--category", "NoSuchCat"); err == nil || !strings.Contains(err.Error(), `category "NoSuchCat" does not exist`) {
		t.Fatalf("expected missing category error, got %v", err)
	}
	if downloadCalls != dlBefore {
		t.Fatalf("preflight refusals must not call genDlToken")
	}

	// 5. qbt add --mteam supports multiple IDs, stamps comment, returns JSON array directly.
	out, err = runCLI(nil, "qbt", "add", "--mteam", "1240594,1240595", "--category", "Anime")
	if err != nil {
		t.Fatalf("qbt add multi --mteam: %v", err)
	}
	var addResults []qbtAddResult
	if err := json.Unmarshal([]byte(out), &addResults); err != nil || len(addResults) != 2 {
		t.Fatalf("addResults = %#v, err = %v", addResults, err)
	}
	if addResults[0].InfoHashV1 != wantHashes1.V1 || addResults[1].InfoHashV1 != wantHashes2.V1 || !addResults[0].AutoTMM || addResults[0].Stopped {
		t.Fatalf("addResults = %#v", addResults)
	}
	if len(addedTorrents) != 2 || !bytes.Contains(addedTorrents[0].metainfo, []byte("7:comment7:1240594")) || !bytes.Contains(addedTorrents[1].metainfo, []byte("7:comment7:1240595")) {
		t.Fatalf("addedTorrents = %#v", addedTorrents)
	}

	// Different hashes can still resolve to the same file. Check the whole
	// batch before submitting even the first addition.
	other := strings.Replace(sampleTorrent1, "test1", "other", 1)
	if _, err := runCLI(strings.NewReader(other), "qbt", "add", outFile, "-", "--category", "Anime"); err == nil || !strings.Contains(err.Error(), "/data/anime/test1") {
		t.Fatalf("expected batch path conflict, got %v", err)
	}
	if len(addedTorrents) != 2 {
		t.Fatalf("conflicting batch added %d torrents", len(addedTorrents)-2)
	}

	// 6. Batch M-Team ID dedup rejects BEFORE downloading ANY ID in the batch.
	existingTorrentsJSON = `[{"hash":"deadbeef","name":"Hei","save_path":"/data","files":[{"name":"Hei"}],"size":1,"amount_left":0,"progress":1,"popularity":1,"availability":1,"seeding_time":1,"added_on":1,"last_activity":1,"eta":0,"state":"uploading","category":"Anime","comment":"1240595"}]`
	dlBefore = downloadCalls
	if _, err := runCLI(nil, "qbt", "add", "--mteam", "1240594,1240595", "--category", "Anime"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected M-Team ID duplicate error, got %v", err)
	}
	if downloadCalls != dlBefore {
		t.Fatalf("batch M-Team ID dedup should prevent calling genDlToken for earlier IDs")
	}

	// 7. Stdin torrent file with --comment, --save-path, --stopped, plus info_hash dedup.
	existingTorrentsJSON = `[]`
	out, err = runCLI(strings.NewReader(sampleTorrent1), "qbt", "add", "-", "--category", "Movie", "--comment", "688185", "--save-path", "/custom", "--stopped")
	if err != nil {
		t.Fatalf("qbt add stdin: %v", err)
	}
	var stdinRes []qbtAddResult
	if err := json.Unmarshal([]byte(out), &stdinRes); err != nil || len(stdinRes) != 1 || stdinRes[0].Comment != "688185" || !stdinRes[0].Stopped || stdinRes[0].AutoTMM {
		t.Fatalf("stdinRes = %#v, err = %v", stdinRes, err)
	}
	last := addedTorrents[len(addedTorrents)-1]
	if last.category != "Movie" || last.savePath != "/custom" || last.autoTMM != "false" || last.stopped != "true" || !bytes.Contains(last.metainfo, []byte("7:comment6:688185")) {
		t.Fatalf("stdin add = %#v", last)
	}

	existingTorrentsJSON = `[{"hash":"` + wantHashes1.V1 + `","name":"Hei","save_path":"/data","files":[{"name":"Hei"}],"size":1,"amount_left":0,"progress":1,"popularity":1,"availability":1,"seeding_time":1,"added_on":1,"last_activity":1,"eta":0,"state":"uploading","category":"Movie","comment":""}]`
	if _, err := runCLI(strings.NewReader(sampleTorrent1), "qbt", "add", "-", "--category", "Movie"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected info_hash duplicate error, got %v", err)
	}

	// 8. Validation errors: neither/both inputs, duplicate --mteam ID, --comment with --mteam, untrimmed --save-path.
	for _, badArgs := range [][]string{
		{"qbt", "add"},
		{"qbt", "add", outFile, "--mteam", "1240594"},
		{"qbt", "add", "--mteam", "1240594,1240594"},
		{"qbt", "add", "--mteam", "1240594", "--comment", "foo"},
		{"qbt", "add", outFile, "--save-path", " /custom "},
	} {
		if _, err := runCLI(nil, badArgs...); err == nil {
			t.Fatalf("expected error for %v", badArgs)
		}
	}

	// 9. Partial failure in a multi-torrent batch still reports already-added items alongside the error.
	existingTorrentsJSON = `[]`
	failSecondAdd = true
	out, err = runCLI(nil, "qbt", "add", "--mteam", "1240594,1240595", "--category", "Anime")
	if err == nil || !strings.Contains(err.Error(), "1240595.torrent") {
		t.Fatalf("expected error naming 1240595.torrent, got %v", err)
	}
	var partial []qbtAddResult
	if jsonErr := json.Unmarshal([]byte(out), &partial); jsonErr != nil || len(partial) != 1 || partial[0].MTeamID != 1240594 {
		t.Fatalf("partial stdout = %q, parsed = %#v, err = %v", out, partial, jsonErr)
	}
}

func writeTestConfig(t *testing.T, mtURL, qbURL string) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	body := "[mteam]\napi-key = \"secret\"\nbase-url = \"" + mtURL + "\"\n[qbittorrent]\nbase-url = \"" + qbURL + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}
