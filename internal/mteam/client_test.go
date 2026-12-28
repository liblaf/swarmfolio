package mteam

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

var fixedNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func TestSearchGlobalFree(t *testing.T) {
	t.Parallel()
	var searchCalls, mallCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/system/promotion/rules":
			_, _ = io.WriteString(w, `{"code":"0","data":[{"id":"42","discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-04 00:00:00","categories":[],"teams":[]}]}`)
		case "/api/torrent/search":
			searchCalls++
			var q searchRequest
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Fatal(err)
			}
			if q.Mode != "all" || q.Discount != "" || q.SortField != "LEECHERS" || q.SortDirection != "DESC" || q.PageSize != 200 {
				t.Fatalf("unexpected query: %#v", q)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"data":[
				{"id":"10","name":"global-free","size":"1024","createdDate":"2026-12-02 00:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":"3","leechers":"9","promotionRule":{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-04 00:00:00"}}},
				{"id":11,"name":"2x-and-global-free","size":2048,"createdDate":"2026-12-02 00:00:00","status":{"discount":"_2X_PERCENT_50","discountEndTime":"2026-12-05 00:00:00","seeders":2,"leechers":5,"promotionRule":{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-04 00:00:00"}}},
				{"id":12,"name":"not-free","size":512,"createdDate":"2026-12-02 00:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":1,"leechers":5}}
			]}}`)
		case "/api/mall/getGlobalFreeSingleListV2":
			mallCalls++
			t.Fatal("global free must not call mall endpoint")
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	got, err := newTestClient(t, server.URL, Config{Timezone: "UTC"}).Search(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if searchCalls != 1 || mallCalls != 0 || len(got) != 2 {
		t.Fatalf("searchCalls=%d mallCalls=%d got=%#v", searchCalls, mallCalls, got)
	}
	wantEnd := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	if got[0].ID != 10 || got[0].UploadMultiplier != 1 || !got[0].FreeUntil.Equal(wantEnd) {
		t.Fatalf("got[0] = %#v", got[0])
	}
	if got[1].ID != 11 || got[1].UploadMultiplier != 2 || !got[1].FreeUntil.Equal(wantEnd) {
		t.Fatalf("got[1] = %#v", got[1])
	}
}

func TestSearchNonGlobalMergesAllSources(t *testing.T) {
	t.Parallel()
	var mallQuery string
	var discounts []string
	var scoped []searchRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/system/promotion/rules":
			_, _ = io.WriteString(w, `{"code":0,"data":[
				{"id":"1","discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-03 00:00:00","categories":["401"],"teams":[]},
				{"id":"3","discount":"_2X_FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-03 00:00:00","categories":["401"],"teams":[]},
				{"id":"2","discount":"FREE","startTime":"2026-12-10 00:00:00","endTime":"2026-12-12 00:00:00","categories":[],"teams":[]}
			]}`)
		case "/api/torrent/search":
			var q searchRequest
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Fatal(err)
			}
			switch q.Discount {
			case "FREE":
				discounts = append(discounts, "FREE")
				_, _ = io.WriteString(w, `{"code":0,"data":{"data":[{"id":1,"name":"free","size":1024,"createdDate":"2026-12-02 01:00:00","status":{"discount":"FREE","discountEndTime":"2026-12-03 00:00:00","seeders":2,"leechers":5}}]}}`)
			case "_2X_FREE":
				discounts = append(discounts, "_2X_FREE")
				_, _ = io.WriteString(w, `{"code":0,"data":{"data":[{"id":2,"name":"double","size":2048,"createdDate":"2026-12-02 01:00:00","status":{"discount":"_2X_FREE","discountEndTime":null,"seeders":1,"leechers":4}}]}}`)
			default:
				scoped = append(scoped, q)
				_, _ = io.WriteString(w, `{"code":0,"data":{"data":[{"id":4,"name":"scoped","size":4096,"createdDate":"2026-12-02 01:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":2,"leechers":6,"promotionRule":{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-03 00:00:00"}}}]}}`)
			}
		case "/api/mall/getGlobalFreeSingleListV2":
			mallQuery = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"code":0,"data":{
				"normalList":[
					{"item":{"status":"ONGOING"},"torrent":null},
					{"item":{"status":"ONGOING"},"torrent":{"id":3,"name":"mall","size":3072,"createdDate":"2026-12-02 01:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":2,"leechers":8,"mallSingleFree":{"status":"ONGOING","startDate":"2026-12-01 00:00:00","endDate":"2026-12-04 00:00:00"}}}},
					{"item":{"status":"PENDING"},"torrent":{"id":99,"name":"pending","size":3072,"createdDate":"2026-12-02 01:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":2,"leechers":8,"mallSingleFree":{"status":"PENDING","startDate":null,"endDate":null}}}}
				],
				"adultList":[
					{"item":{"status":"ONGOING"},"torrent":{"id":88,"name":"adult","size":3072,"createdDate":"2026-12-02 01:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":2,"leechers":8,"mallSingleFree":{"status":"ONGOING","startDate":"2026-12-01 00:00:00","endDate":"2026-12-04 00:00:00"}}}}
				]
			}}`)
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	got, err := newTestClient(t, server.URL, Config{Timezone: "UTC"}).Search(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if mallQuery != "" || len(discounts) != 2 || len(scoped) != 1 || len(got) != 4 {
		t.Fatalf("mallQuery=%q discounts=%v scoped=%#v got=%#v", mallQuery, discounts, scoped, got)
	}
	if got[0].ID != 1 || got[1].ID != 2 || got[2].ID != 3 || got[3].ID != 4 {
		t.Fatalf("unexpected IDs: %#v", got)
	}
}

func TestResolvePromotionLayers(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, "https://example.test", Config{Timezone: "UTC"})

	t.Run("PENDING mallSingleFree is not free", func(t *testing.T) {
		raw := json.RawMessage(`{"id":1,"name":"pending","size":1,"createdDate":"2026-12-01 00:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":1,"leechers":1,"mallSingleFree":{"status":"PENDING","startDate":null,"endDate":null}}}`)
		got, err := c.decodeTorrent(raw, fixedNow)
		if err != nil || got.Free {
			t.Fatalf("got=%#v err=%v", got, err)
		}
	})

	t.Run("ONGOING mallSingleFree missing endDate fails", func(t *testing.T) {
		raw := json.RawMessage(`{"id":1,"name":"bad","size":1,"createdDate":"2026-12-01 00:00:00","status":{"discount":"NORMAL","discountEndTime":null,"seeders":1,"leechers":1,"mallSingleFree":{"status":"ONGOING","startDate":"2026-12-01 00:00:00","endDate":null}}}`)
		if _, err := c.decodeTorrent(raw, fixedNow); err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("overlapping timed layers pick latest end", func(t *testing.T) {
		raw := json.RawMessage(`{"id":1,"name":"overlap","size":1,"createdDate":"2026-12-01 00:00:00","status":{"discount":"FREE","discountEndTime":"2026-12-03 00:00:00","seeders":1,"leechers":1,"promotionRule":{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-05 00:00:00"},"mallSingleFree":{"status":"ONGOING","startDate":"2026-12-01 00:00:00","endDate":"2026-12-04 00:00:00"}}}`)
		got, err := c.decodeTorrent(raw, fixedNow)
		if err != nil || !got.Free || !got.FreeUntil.Equal(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("got=%#v err=%v", got, err)
		}
	})

	t.Run("permanent layer overrides timed layer", func(t *testing.T) {
		raw := json.RawMessage(`{"id":1,"name":"perm","size":1,"createdDate":"2026-12-01 00:00:00","status":{"discount":"FREE","discountEndTime":null,"seeders":1,"leechers":1,"promotionRule":{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-05 00:00:00"}}}`)
		got, err := c.decodeTorrent(raw, fixedNow)
		if err != nil || !got.Free || !got.FreeUntil.IsZero() {
			t.Fatalf("got=%#v err=%v", got, err)
		}
	})

	t.Run("missing discountEndTime on FREE fails", func(t *testing.T) {
		raw := json.RawMessage(`{"id":1,"name":"bad","size":1,"createdDate":"2026-12-01 00:00:00","status":{"discount":"FREE","seeders":1,"leechers":1}}`)
		if _, err := c.decodeTorrent(raw, fixedNow); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestIncompletePaginatesAndIncludesNonFree(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/member/profile":
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"42"}}`)
		case "/api/member/getUserTorrentList":
			var req struct {
				PageNumber int `json:"pageNumber"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.PageNumber == 1 {
				_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":"2","data":[{"torrent":{"id":1,"name":"free","size":1,"createdDate":"2026-12-01 00:00:00","status":{"discount":"FREE","discountEndTime":null,"seeders":1,"leechers":1}}}]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":"2","data":[{"torrent":null},{"torrent":{"id":2,"name":"normal","size":2,"createdDate":"2026-12-01 00:00:00","status":{"discount":"PERCENT_50","discountEndTime":"2026-12-04 00:00:00","seeders":1,"leechers":1}}}]}}`)
		}
	}))
	defer server.Close()

	offers, err := newTestClient(t, server.URL, Config{Timezone: "UTC"}).Incomplete(context.Background())
	if err != nil || len(offers) != 2 || !offers[0].Free || offers[1].Free {
		t.Fatalf("offers=%#v err=%v", offers, err)
	}
}

func TestDownloadAndDailyLimit(t *testing.T) {
	t.Parallel()
	const tokenURL = "https://download.test/torrent?token=secret"
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"code":0,"data":"` + tokenURL + `"}`
		if req.URL.Host == "download.test" {
			body = `{"code":1,"message":"相同種子當天最多下載10次","data":null}`
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	_, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).Download(context.Background(), 7)
	if !errors.Is(err, ErrTorrentDownloadLimit) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("Download err = %v", err)
	}

	// Transport errors must redact token URL while preserving underlying error reason.
	transportErr := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "download.test" {
			return nil, errors.New("connection reset")
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":"` + tokenURL + `"}`)), Request: req}, nil
	})
	_, err = newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transportErr}}).Download(context.Background(), 7)
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("Download transport err = %v", err)
	}

	// HTTP error status from download host should remain visible without leaking URL.
	statusErr := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "download.test" {
			return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("bad gw")), Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":"` + tokenURL + `"}`)), Request: req}, nil
	})
	_, err = newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: statusErr}}).Download(context.Background(), 7)
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "502") {
		t.Fatalf("Download HTTP err = %v", err)
	}

	// Daily limit returned directly by genDlToken must also map to ErrTorrentDownloadLimit.
	genLimit := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":1,"message":"相同種子當天最多下載10次","data":null}`)), Request: req}, nil
	})
	_, err = newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: genLimit}}).Download(context.Background(), 7)
	if !errors.Is(err, ErrTorrentDownloadLimit) {
		t.Fatalf("genDlToken limit err = %v", err)
	}

	// Non-HTTPS redirects during torrent download must be rejected without leaking token.
	httpRedirect := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "download.test" {
			return &http.Response{
				StatusCode: http.StatusFound,
				Status:     "302 Found",
				Header:     http.Header{"Location": {"http://insecure.test/file.torrent?token=secret"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":"` + tokenURL + `"}`)), Request: req}, nil
	})
	_, err = newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: httpRedirect}}).Download(context.Background(), 7)
	if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("download redirect err = %v", err)
	}
}

func TestNewClientValidation(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]Config{
		"missing key":  {BaseURL: "https://api.m-team.cc"},
		"bad scheme":   {APIKey: "k", BaseURL: "ftp://api.m-team.cc"},
		"force query":  {APIKey: "k", BaseURL: "https://api.m-team.cc?"},
		"bad pageSize": {APIKey: "k", PageSize: 201},
		"bad timezone": {APIKey: "k", Timezone: "No/Such_Zone"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewClient(cfg); err == nil {
				t.Fatalf("NewClient succeeded for %s", name)
			}
		})
	}
}

func TestSearchRetriesTransientGatewayError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/api/system/promotion/rules" {
				calls++
				if calls == 1 {
					return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("bad gateway")), Request: req}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":[{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-04 00:00:00","categories":[],"teams":[]}]}`)), Request: req}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"data":[]}}`)), Request: req}, nil
		})
		if _, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).Search(context.Background()); err != nil || calls != 2 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})
}

func TestPostRetryRateLimit(t *testing.T) {
	t.Run("retries M-Team API code 4 until success", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body := `{"code":0,"data":{"totalPages":1,"data":[]}}`
				if calls <= 2 {
					body = `{"code":"4","message":"請求過於頻繁","data":null}`
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			_, _, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).SearchRaw(context.Background(), KeywordSearchOptions{Keyword: "test"})
			if err != nil || calls != 3 {
				t.Fatalf("err=%v calls=%d, want nil and 3", err, calls)
			}
		})
	})

	t.Run("retries HTTP 429 until success", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return &http.Response{StatusCode: http.StatusTooManyRequests, Status: "429 Too Many Requests", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("rate limited")), Request: req}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"totalPages":1,"data":[]}}`)), Request: req}, nil
			})
			_, _, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).SearchRaw(context.Background(), KeywordSearchOptions{Keyword: "test"})
			if err != nil || calls != 2 {
				t.Fatalf("err=%v calls=%d, want nil and 2", err, calls)
			}
		})
	})

	t.Run("does not retry non-rate-limit API error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"1","message":"forbidden","data":null}`)), Request: req}, nil
			})
			_, _, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).SearchRaw(context.Background(), KeywordSearchOptions{Keyword: "test"})
			if err == nil || !strings.Contains(err.Error(), "API error 1") || calls != 1 {
				t.Fatalf("err=%v calls=%d, want API error 1 on 1 call", err, calls)
			}
		})
	})

	t.Run("fails after max attempts on persistent rate limit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":4,"message":"請求過於頻繁","data":null}`)), Request: req}, nil
			})
			_, _, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).SearchRaw(context.Background(), KeywordSearchOptions{Keyword: "test"})
			if err == nil || !strings.Contains(err.Error(), "after 5 attempts") || !strings.Contains(err.Error(), "API error 4") || calls != 5 {
				t.Fatalf("err=%v calls=%d, want after 5 attempts API error 4", err, calls)
			}
		})
	})

	t.Run("Download retries genDlToken rate limit without classifying as DownloadRefusedError", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			genCalls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "download.test" {
					return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("d4:infod4:name1:xee")), Request: req}, nil
				}
				genCalls++
				if genCalls == 1 {
					return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":4,"message":"請求過於頻繁","data":null}`)), Request: req}, nil
				}
				if genCalls == 2 {
					return &http.Response{StatusCode: http.StatusTooManyRequests, Status: "429 Too Many Requests", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("rate limited")), Request: req}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0,"data":"https://download.test/file.torrent?token=secret"}`)), Request: req}, nil
			})
			data, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).Download(context.Background(), 7)
			if err != nil || genCalls != 3 || string(data) != "d4:infod4:name1:xee" {
				t.Fatalf("data=%q err=%v genCalls=%d", data, err, genCalls)
			}
		})
	})

	t.Run("Download persistent rate limit does not return DownloadRefusedError", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			genCalls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				genCalls++
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":4,"message":"請求過於頻繁","data":null}`)), Request: req}, nil
			})
			_, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).Download(context.Background(), 7)
			var refused *DownloadRefusedError
			if err == nil || errors.As(err, &refused) || genCalls != 5 {
				t.Fatalf("err=%v refused=%v genCalls=%d", err, refused, genCalls)
			}
		})
	})

	t.Run("Download does not retry 502 gateway errors", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			genCalls := 0
			transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				genCalls++
				return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("bad gw")), Request: req}, nil
			})
			if _, err := newTestClient(t, "https://mteam.test", Config{HTTPClient: &http.Client{Transport: transport}}).Download(context.Background(), 7); err == nil || genCalls != 1 {
				t.Fatalf("err=%v genCalls=%d, want 1 attempt", err, genCalls)
			}
		})
	})
}

func newTestClient(t *testing.T, baseURL string, cfg Config) *Client {
	t.Helper()
	cfg.BaseURL = baseURL
	cfg.APIKey = "key"
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return fixedNow }
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
