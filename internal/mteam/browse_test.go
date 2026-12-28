package mteam

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSearchRaw(t *testing.T) {
	t.Parallel()
	const rawItem = `{"id":"1240594","name":"Hei.2.REPACK","smallDescr":null,"size":"13820957096","category":"405","standard":"1","videoCodec":"16","labelsNew":["中字"],"status":{"discount":"PERCENT_50","discountEndTime":null,"seeders":"15","leechers":"1","comments":"1","promotionRule":{"discount":"FREE","startTime":"2026-12-01 00:00:00","endTime":"2026-12-03 23:59:59"}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/torrent/search" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		var req struct {
			Keyword       string   `json:"keyword"`
			Mode          string   `json:"mode"`
			Categories    []string `json:"categories"`
			Discount      string   `json:"discount"`
			SortField     string   `json:"sortField"`
			SortDirection string   `json:"sortDirection"`
			PageNumber    int      `json:"pageNumber"`
			PageSize      int      `json:"pageSize"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Mode != "normal" || req.Discount != "FREE" || len(req.Categories) != 1 || req.Categories[0] != "405" || req.SortField != "SEEDERS" || req.SortDirection != "DESC" || req.PageNumber != 1 {
			t.Fatalf("unexpected request: %#v", req)
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":"2","data":[`+rawItem+`]}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, Config{})
	results, totalPages, err := client.SearchRaw(context.Background(), KeywordSearchOptions{
		Keyword:       "罗小黑战记2",
		Mode:          "normal",
		Categories:    []string{"405"},
		Discount:      "FREE",
		SortField:     "SEEDERS",
		SortDirection: "desc",
	})
	if err != nil {
		t.Fatalf("SearchRaw: %v", err)
	}
	if totalPages != 2 || len(results) != 1 {
		t.Fatalf("totalPages=%d len=%d", totalPages, len(results))
	}
	if string(results[0]) != rawItem {
		t.Fatalf("raw item changed:\ngot:  %s\nwant: %s", results[0], rawItem)
	}
	id, err := RawTorrentID(results[0])
	if err != nil || id != 1240594 {
		t.Fatalf("RawTorrentID = (%d, %v), want (1240594, nil)", id, err)
	}

	// Empty keyword browse with filters must work.
	if _, _, err := client.SearchRaw(context.Background(), KeywordSearchOptions{
		Mode:          "normal",
		Categories:    []string{"405"},
		Discount:      "FREE",
		SortField:     "SEEDERS",
		SortDirection: "DESC",
	}); err != nil {
		t.Fatalf("empty keyword SearchRaw: %v", err)
	}
	if _, _, err := client.SearchRaw(context.Background(), KeywordSearchOptions{SortDirection: "DESC"}); err == nil {
		t.Fatal("expected error for sort direction without sort field")
	}
	if _, _, err := client.SearchRaw(context.Background(), KeywordSearchOptions{SortField: "SEEDERS", SortDirection: "UP"}); err == nil {
		t.Fatal("expected error for invalid sort direction")
	}
}

func TestDetailFilesCommentsCategoriesRaw(t *testing.T) {
	t.Parallel()
	const (
		rawDetail     = `{"id":"1240594","name":"Hei.2","standard":"1","videoCodec":"16","mediainfo":"General\nFormat : Matroska","descr":"REPACK Notes","status":{"discount":"NORMAL","promotionRule":{"discount":"FREE"}}}`
		rawFiles      = `[{"name":"E01.mkv","size":"1234"},{"name":"E02.mkv","size":5678}]`
		rawComment1   = `{"id":"1","createdDate":"2026-08-30 09:17:36","text":"first"}`
		rawComment2   = `{"id":2,"createdDate":"2026-08-31 10:00:00","text":"second"}`
		rawCategories = `{"list":[{"id":"449","parent":null,"nameEng":"Anime","nameChs":"動漫"}]}`
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/torrent/detail":
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Errorf("detail Content-Type = %q", r.Header.Get("Content-Type"))
			}
			if err := r.ParseForm(); err != nil || r.FormValue("id") != "1240594" {
				t.Fatalf("detail form = %v, err = %v", r.Form, err)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":`+rawDetail+`}`)
		case "/api/torrent/files":
			if err := r.ParseForm(); err != nil || r.FormValue("id") != "1240594" {
				t.Fatalf("files form = %v", r.Form)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":`+rawFiles+`}`)
		case "/api/comment/fetchList":
			var req struct {
				RelationID string `json:"relationId"`
				Type       string `json:"type"`
				PageNumber int    `json:"pageNumber"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.RelationID != "1240594" || req.Type != "TORRENT" {
				t.Fatalf("comment req = %#v", req)
			}
			if req.PageNumber == 1 {
				_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":2,"data":[`+rawComment1+`]}}`)
			} else {
				_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":2,"data":[`+rawComment2+`]}}`)
			}
		case "/api/torrent/categoryList":
			_, _ = io.WriteString(w, `{"code":0,"data":`+rawCategories+`}`)
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, Config{})

	detail, err := client.DetailRaw(context.Background(), 1240594)
	if err != nil || string(detail) != rawDetail {
		t.Fatalf("DetailRaw = (%s, %v)", detail, err)
	}
	files, err := client.FilesRaw(context.Background(), 1240594)
	if err != nil || string(files) != rawFiles {
		t.Fatalf("FilesRaw = (%s, %v)", files, err)
	}
	comments, err := client.CommentsRaw(context.Background(), 1240594)
	if err != nil || len(comments) != 2 || string(comments[0]) != rawComment1 || string(comments[1]) != rawComment2 {
		t.Fatalf("CommentsRaw = (%s, %v)", comments, err)
	}
	cats, err := client.CategoriesRaw(context.Background())
	if err != nil || string(cats) != rawCategories {
		t.Fatalf("CategoriesRaw = (%s, %v)", cats, err)
	}

	if _, err := client.DetailRaw(context.Background(), 0); err == nil {
		t.Fatal("expected error for non-positive DetailRaw ID")
	}
	if _, err := client.FilesRaw(context.Background(), -1); err == nil {
		t.Fatal("expected error for non-positive FilesRaw ID")
	}
	if _, err := client.CommentsRaw(context.Background(), 0); err == nil {
		t.Fatal("expected error for non-positive CommentsRaw ID")
	}
}

func TestRawPostAndGuardrails(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/system/promotion/rules":
			if r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
			}
			_, _ = io.WriteString(w, `{"code":0,"data":[{"id":"42","discount":"FREE"}]}`)
		case "/api/torrent/detail":
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
			}
			_ = r.ParseForm()
			if r.FormValue("id") != "7" {
				t.Fatalf("form = %v", r.Form)
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"7"}}`)
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, Config{})

	got, err := client.RawPost(context.Background(), "/api/system/promotion/rules", nil)
	if err != nil || string(got) != `[{"id":"42","discount":"FREE"}]` {
		t.Fatalf("RawPost = (%s, %v)", got, err)
	}
	gotForm, err := client.RawPostForm(context.Background(), "/api/torrent/detail", url.Values{"id": {"7"}})
	if err != nil || string(gotForm) != `{"id":"7"}` {
		t.Fatalf("RawPostForm = (%s, %v)", gotForm, err)
	}

	if _, err := client.RawPost(context.Background(), "/api/torrent/genDlToken", nil); err == nil || !strings.Contains(err.Error(), "genDlToken") {
		t.Fatalf("expected genDlToken refusal, got %v", err)
	}
	if _, err := client.RawPostForm(context.Background(), "/api/torrent/../torrent/genDlToken", url.Values{"id": {"7"}}); err == nil || !strings.Contains(err.Error(), "genDlToken") {
		t.Fatalf("expected cleaned genDlToken refusal, got %v", err)
	}
	if _, err := client.RawPost(context.Background(), "https://evil.test/x", nil); err == nil {
		t.Fatal("expected absolute URL refusal")
	}
	if _, err := client.RawPost(context.Background(), "//evil.test/api/test", nil); err == nil {
		t.Fatal("expected protocol-relative URL refusal")
	}
	if _, err := client.RawPost(context.Background(), "/api/test", []byte("{not-json")); err == nil {
		t.Fatal("expected invalid JSON refusal")
	}
}

func TestCommentsRawPaginatesWhenTotalPagesOmitted(t *testing.T) {
	t.Parallel()
	page1Items := make([]string, commentPageSize)
	for i := range page1Items {
		page1Items[i] = `{"id":"1"}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PageNumber int `json:"pageNumber"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.PageNumber == 1 {
			_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":null,"data":[`+strings.Join(page1Items, ",")+`]}}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{"totalPages":null,"data":[{"id":"51"}]}}`)
	}))
	defer srv.Close()

	comments, err := newTestClient(t, srv.URL, Config{}).CommentsRaw(context.Background(), 1240594)
	if err != nil || len(comments) != commentPageSize+1 {
		t.Fatalf("CommentsRaw len=%d err=%v, want %d", len(comments), err, commentPageSize+1)
	}
}
