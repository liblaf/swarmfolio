// Package mteam is a minimal, stateless client for the M-Team API.
package mteam

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultBaseURL     = "https://api.m-team.cc"
	maxResponseBytes   = 16 << 20
	offerPageSize      = 200
	apiCodeRateLimited = 4
)

// ErrTorrentDownloadLimit means M-Team rejected a metainfo download because
// this torrent reached its 10/day allowance.
var ErrTorrentDownloadLimit = errors.New("daily torrent download limit reached")

// DownloadRefusedError means the download endpoint returned a JSON API error
// instead of metainfo. Upstream text is omitted to avoid leaking private URLs.
type DownloadRefusedError struct {
	Code int64
}

func (e *DownloadRefusedError) Error() string {
	return fmt.Sprintf("download API error %d", e.Code)
}

// Config configures an M-Team API client.
type Config struct {
	BaseURL    string
	APIKey     string
	Mode       string
	PageSize   int
	Timezone   string
	HTTPClient *http.Client
	Now        func() time.Time
}

// Torrent is an M-Team torrent with its three-layer promotion resolved at the
// moment it was observed.
type Torrent struct {
	ID               int64     `json:"id"`
	Name             string    `json:"name"`
	Size             int64     `json:"size"`
	Seeders          int64     `json:"seeders"`
	Leechers         int64     `json:"leechers"`
	Free             bool      `json:"free"`
	UploadMultiplier int       `json:"upload_multiplier"`   // 2 when a 2x upload bonus is active, else 1.
	FreeUntil        time.Time `json:"free_until,omitzero"` // Zero means open-ended (permanent) when Free is true.
}

// Client talks to the M-Team HTTP API.
type Client struct {
	baseURL        *url.URL
	apiKey         string
	mode           string
	pageSize       int
	location       *time.Location
	noRedirectHTTP *http.Client
	downloadHTTP   *http.Client
	now            func() time.Time
}

// NewClient validates cfg and returns an M-Team client.
func NewClient(cfg Config) (*Client, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("mteam: API key is required")
	}
	base := cfg.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("mteam: invalid base URL %q", base)
	}
	pageSize := cfg.PageSize
	if pageSize == 0 {
		pageSize = 200
	}
	if pageSize < 1 || pageSize > 200 {
		return nil, fmt.Errorf("mteam: page-size must be in [1, 200], got %d", pageSize)
	}
	mode := cfg.Mode
	if mode == "" {
		mode = "all"
	}
	zone := cfg.Timezone
	if zone == "" {
		zone = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("mteam: load timezone %q: %w", zone, err)
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	noRedirect := *hc
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	download := *hc
	download.Jar = nil
	prevRedirect := download.CheckRedirect
	download.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		req.Header.Del("Referer")
		if req.URL.Scheme != "https" || req.URL.Host == "" {
			return errors.New("mteam: download redirect must use HTTPS")
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("mteam: too many redirects")
		}
		return nil
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Client{
		baseURL:        u,
		apiKey:         cfg.APIKey,
		mode:           mode,
		pageSize:       pageSize,
		location:       loc,
		noRedirectHTTP: &noRedirect,
		downloadHTTP:   &download,
		now:            now,
	}, nil
}

// Search collects currently free candidates ordered by LEECHERS DESC.
// During a site-wide free promotion it runs one unfiltered search; otherwise it
// merges FREE, _2X_FREE, ongoing non-adult mall single-free entries, and any
// active scoped promotion rules. Every item is confirmed via its own status.
func (c *Client) Search(ctx context.Context) ([]Torrent, error) {
	now := c.now()
	rules, err := c.activeFreeRules(ctx, now)
	if err != nil {
		return nil, err
	}

	var results []Torrent
	seen := make(map[int64]bool)
	collect := func(raw json.RawMessage, source string) error {
		t, err := c.decodeTorrent(raw, now)
		if err != nil {
			return fmt.Errorf("mteam: %s: %w", source, err)
		}
		if !t.Free || seen[t.ID] {
			return nil
		}
		seen[t.ID] = true
		results = append(results, t)
		return nil
	}

	globalFree := false
	var scoped []promoRule
	seenScope := make(map[string]bool)
	for _, rule := range rules {
		if len(rule.categories) == 0 && len(rule.teams) == 0 {
			globalFree = true
			break
		}
		key := rule.scopeKey()
		if seenScope[key] {
			continue
		}
		seenScope[key] = true
		scoped = append(scoped, rule)
	}

	if globalFree {
		if err := c.searchQuery(ctx, searchRequest{
			PageNumber:    1,
			PageSize:      c.pageSize,
			Mode:          c.mode,
			SortField:     "LEECHERS",
			SortDirection: "DESC",
		}, "search global free", collect); err != nil {
			return nil, err
		}
		return results, nil
	}

	for _, discount := range []string{"FREE", "_2X_FREE"} {
		if err := c.searchQuery(ctx, searchRequest{
			PageNumber:    1,
			PageSize:      c.pageSize,
			Mode:          c.mode,
			Discount:      discount,
			SortField:     "LEECHERS",
			SortDirection: "DESC",
		}, "search "+discount, collect); err != nil {
			return nil, err
		}
	}
	if err := c.mallSingleFree(ctx, collect); err != nil {
		return nil, err
	}
	for i, rule := range scoped {
		if err := c.searchQuery(ctx, searchRequest{
			PageNumber:    1,
			PageSize:      c.pageSize,
			Mode:          c.mode,
			Categories:    rule.categories,
			Teams:         rule.teams,
			SortField:     "LEECHERS",
			SortDirection: "DESC",
		}, fmt.Sprintf("search promotion rule %d", i+1), collect); err != nil {
			return nil, err
		}
	}
	return results, nil
}

// Incomplete returns all currently incomplete torrents on the M-Team account,
// including torrents whose free promotion has ended.
func (c *Client) Incomplete(ctx context.Context) ([]Torrent, error) {
	now := c.now()
	memberID, err := c.memberID(ctx)
	if err != nil {
		return nil, err
	}
	var offers []Torrent
	seen := make(map[int64]bool)
	for page := 1; ; page++ {
		body, err := json.Marshal(struct {
			UserID     int64  `json:"userid"`
			Type       string `json:"type"`
			PageNumber int    `json:"pageNumber"`
			PageSize   int    `json:"pageSize"`
		}{UserID: memberID, Type: "INCOMPLETE", PageNumber: page, PageSize: offerPageSize})
		if err != nil {
			return nil, err
		}
		payload, err := c.postRetry(ctx, "/api/member/getUserTorrentList", body)
		if err != nil {
			return nil, fmt.Errorf("mteam: incomplete page %d: %w", page, err)
		}
		var result struct {
			TotalPages optionalStringOrNumber `json:"totalPages"`
			Data       []struct {
				Torrent json.RawMessage `json:"torrent"`
			} `json:"data"`
		}
		if err := decodeEnvelope(payload, &result); err != nil {
			return nil, fmt.Errorf("mteam: incomplete page %d: %w", page, err)
		}
		totalPages, err := result.TotalPages.Int64("totalPages")
		if err != nil {
			return nil, fmt.Errorf("mteam: incomplete page %d: %w", page, err)
		}
		for _, item := range result.Data {
			if isNullJSON(item.Torrent) {
				continue
			}
			t, err := c.decodeTorrent(item.Torrent, now)
			if err != nil {
				return nil, fmt.Errorf("mteam: incomplete page %d: %w", page, err)
			}
			if !seen[t.ID] {
				seen[t.ID] = true
				offers = append(offers, t)
			}
		}
		if len(result.Data) == 0 || (totalPages > 0 && int64(page) >= totalPages) || (totalPages == 0 && len(result.Data) < offerPageSize) {
			return offers, nil
		}
	}
}

// Download fetches the .torrent metainfo bytes for id.
func (c *Client) Download(ctx context.Context, id int64) ([]byte, error) {
	if id <= 0 {
		return nil, fmt.Errorf("mteam: torrent ID must be positive, got %d", id)
	}
	payload, err := c.genDlToken(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkDownloadAPIError(payload); err != nil {
		return nil, fmt.Errorf("mteam: generate download token: %w", err)
	}
	var token string
	if err := decodeEnvelope(payload, &token); err != nil {
		return nil, fmt.Errorf("mteam: generate download token: %w", err)
	}
	tokenURL, err := url.Parse(token)
	if err != nil || tokenURL.Scheme != "https" || tokenURL.Host == "" {
		return nil, errors.New("mteam: invalid download token URL")
	}
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("mteam: download torrent: %w", redactURLError(err))
	}
	dlResp, err := c.downloadHTTP.Do(dlReq)
	if err != nil {
		return nil, fmt.Errorf("mteam: download torrent: %w", redactURLError(err))
	}
	data, err := readResponse(dlResp)
	if err != nil {
		return nil, fmt.Errorf("mteam: download torrent: %w", redactURLError(err))
	}
	if err := checkDownloadAPIError(data); err != nil {
		return nil, fmt.Errorf("mteam: download torrent: %w", err)
	}
	if len(data) < 2 || data[0] != 'd' || data[len(data)-1] != 'e' {
		return nil, errors.New("mteam: download torrent: response is not valid torrent metainfo")
	}
	return data, nil
}

// genDlToken requests a download token, retrying only explicit rate-limit
// responses (HTTP 429 or API code 4) where no token was generated. Network
// timeouts and 5xx errors are not retried to avoid double-spending daily quota.
func (c *Client) genDlToken(ctx context.Context, id int64) ([]byte, error) {
	endpoint := "/api/torrent/genDlToken?id=" + strconv.FormatInt(id, 10)
	payload, err := c.doPostWithRetry(ctx, endpoint, "", nil, false)
	if err != nil {
		return nil, fmt.Errorf("mteam: generate download token: %w", err)
	}
	return payload, nil
}

type promoRule struct {
	categories []string
	teams      []string
}

func (r promoRule) scopeKey() string {
	cats := slices.Clone(r.categories)
	teams := slices.Clone(r.teams)
	slices.Sort(cats)
	slices.Sort(teams)
	cats = slices.Compact(cats)
	teams = slices.Compact(teams)
	return strings.Join(cats, "\x1f") + "\x00" + strings.Join(teams, "\x1f")
}

func (c *Client) activeFreeRules(ctx context.Context, now time.Time) ([]promoRule, error) {
	payload, err := c.postRetry(ctx, "/api/system/promotion/rules", []byte("{}"))
	if err != nil {
		return nil, fmt.Errorf("mteam: promotion rules: %w", err)
	}
	var rawRules []rawPromoRule
	if err := decodeEnvelope(payload, &rawRules); err != nil {
		return nil, fmt.Errorf("mteam: promotion rules: %w", err)
	}
	var active []promoRule
	for _, r := range rawRules {
		if !isFreeDiscount(r.Discount) {
			continue
		}
		start, err := parseOptionalTime(r.StartTime, c.location)
		if err != nil {
			return nil, fmt.Errorf("mteam: promotion rule startTime: %w", err)
		}
		end, err := parseOptionalTime(r.EndTime, c.location)
		if err != nil {
			return nil, fmt.Errorf("mteam: promotion rule endTime: %w", err)
		}
		if !isActiveWindow(now, start, end) {
			continue
		}
		active = append(active, promoRule{
			categories: stringList(r.Categories),
			teams:      stringList(r.Teams),
		})
	}
	return active, nil
}

func (c *Client) searchQuery(ctx context.Context, query searchRequest, source string, collect func(json.RawMessage, string) error) error {
	body, err := json.Marshal(query)
	if err != nil {
		return err
	}
	payload, err := c.postRetry(ctx, "/api/torrent/search", body)
	if err != nil {
		return fmt.Errorf("mteam: %s: %w", source, err)
	}
	var page struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := decodeEnvelope(payload, &page); err != nil {
		return fmt.Errorf("mteam: %s: %w", source, err)
	}
	for _, item := range page.Data {
		if err := collect(item, source); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) mallSingleFree(ctx context.Context, collect func(json.RawMessage, string) error) error {
	payload, err := c.postRetry(ctx, "/api/mall/getGlobalFreeSingleListV2", []byte("{}"))
	if err != nil {
		return fmt.Errorf("mteam: mall single free: %w", err)
	}
	var result struct {
		NormalList []struct {
			Item struct {
				Status string `json:"status"`
			} `json:"item"`
			Torrent json.RawMessage `json:"torrent"`
		} `json:"normalList"`
	}
	if err := decodeEnvelope(payload, &result); err != nil {
		return fmt.Errorf("mteam: mall single free: %w", err)
	}
	for _, entry := range result.NormalList {
		if entry.Item.Status != "ONGOING" || isNullJSON(entry.Torrent) {
			continue
		}
		if err := collect(entry.Torrent, "mall single free"); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) memberID(ctx context.Context) (int64, error) {
	payload, err := c.postRetry(ctx, "/api/member/profile", []byte("{}"))
	if err != nil {
		return 0, fmt.Errorf("mteam: member profile: %w", err)
	}
	var profile struct {
		ID stringOrNumber `json:"id"`
	}
	if err := decodeEnvelope(payload, &profile); err != nil {
		return 0, fmt.Errorf("mteam: member profile: %w", err)
	}
	id, err := profile.ID.Int64("member ID")
	if err != nil || id <= 0 {
		return 0, errors.New("mteam: invalid member ID")
	}
	return id, nil
}

func (c *Client) postRetry(ctx context.Context, endpoint string, body []byte) ([]byte, error) {
	return c.doPostWithRetry(ctx, endpoint, "application/json", body, true)
}

func (c *Client) postFormRetry(ctx context.Context, endpoint string, form url.Values) ([]byte, error) {
	return c.doPostWithRetry(ctx, endpoint, "application/x-www-form-urlencoded", []byte(form.Encode()), true)
}

func (c *Client) doPostWithRetry(ctx context.Context, endpoint, contentType string, body []byte, retryTransient bool) ([]byte, error) {
	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var bodyReader io.Reader
		if len(body) > 0 {
			bodyReader = bytes.NewReader(body)
		}
		req, err := c.newRequest(ctx, http.MethodPost, endpoint, bodyReader)
		if err != nil {
			return nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := c.noRedirectHTTP.Do(req)
		retry := false
		if err == nil {
			var payload []byte
			payload, err = readResponse(resp)
			switch {
			case err == nil:
				if err = rateLimitError(payload); err == nil {
					return payload, nil
				}
				retry = true
			case resp.StatusCode == http.StatusTooManyRequests:
				retry = true
			case retryTransient:
				switch resp.StatusCode {
				case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
					retry = true
				}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !retry && retryTransient {
			var netErr net.Error
			if resp == nil || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
				retry = errors.As(err, &netErr) && netErr.Timeout()
			}
		}
		if !retry {
			return nil, err
		}
		if attempt == maxAttempts {
			return nil, fmt.Errorf("after %d attempts: %w", attempt, err)
		}
		timer := time.NewTimer(time.Second << (attempt - 1))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) decodeTorrent(raw json.RawMessage, now time.Time) (Torrent, error) {
	var item rawTorrent
	if err := json.Unmarshal(raw, &item); err != nil {
		return Torrent{}, fmt.Errorf("invalid torrent: %w", err)
	}
	id, err := item.ID.Int64("id")
	if err != nil || id <= 0 {
		return Torrent{}, fmt.Errorf("invalid torrent id %q", item.ID)
	}
	size, err := item.Size.Int64("size")
	if err != nil || size <= 0 {
		return Torrent{}, fmt.Errorf("invalid torrent size %q", item.Size)
	}
	if item.Name == "" {
		return Torrent{}, errors.New("empty torrent name")
	}
	seeders, err := item.Status.Seeders.Int64("seeders")
	if err != nil {
		return Torrent{}, err
	}
	leechers, err := item.Status.Leechers.Int64("leechers")
	if err != nil {
		return Torrent{}, err
	}
	free, mult, freeUntil, err := resolvePromotion(item.Status, now, c.location)
	if err != nil {
		return Torrent{}, err
	}
	return Torrent{
		ID:               id,
		Name:             item.Name,
		Size:             size,
		Seeders:          seeders,
		Leechers:         leechers,
		Free:             free,
		UploadMultiplier: mult,
		FreeUntil:        freeUntil,
	}, nil
}

// resolvePromotion merges M-Team's three promotion layers at now:
//  1. status.discount + status.discountEndTime
//  2. status.promotionRule (site-wide or scoped rule)
//  3. status.mallSingleFree (only when status == "ONGOING")
func resolvePromotion(status rawStatus, now time.Time, loc *time.Location) (free bool, mult int, freeUntil time.Time, err error) {
	if status.Discount == "" {
		return false, 0, time.Time{}, errors.New("empty status.discount")
	}
	var selfEnd time.Time
	if len(status.DiscountEndTime) == 0 {
		if isFreeDiscount(status.Discount) || is2XDiscount(status.Discount) {
			return false, 0, time.Time{}, errors.New("missing status.discountEndTime")
		}
	} else {
		selfEnd, err = parseOptionalTime(status.DiscountEndTime, loc)
		if err != nil {
			return false, 0, time.Time{}, fmt.Errorf("invalid discountEndTime: %w", err)
		}
	}

	mult = 1
	permanent := false
	addFree := func(end time.Time) {
		free = true
		if end.IsZero() {
			permanent = true
			freeUntil = time.Time{}
			return
		}
		if !permanent && (freeUntil.IsZero() || end.After(freeUntil)) {
			freeUntil = end
		}
	}

	if selfEnd.IsZero() || selfEnd.After(now) {
		if isFreeDiscount(status.Discount) {
			addFree(selfEnd)
		}
		if is2XDiscount(status.Discount) {
			mult = 2
		}
	}

	if rule := status.PromotionRule; rule != nil && rule.Discount != "" {
		start, err := parseOptionalTime(rule.StartTime, loc)
		if err != nil {
			return false, 0, time.Time{}, fmt.Errorf("invalid promotionRule.startTime: %w", err)
		}
		end, err := parseOptionalTime(rule.EndTime, loc)
		if err != nil {
			return false, 0, time.Time{}, fmt.Errorf("invalid promotionRule.endTime: %w", err)
		}
		if isActiveWindow(now, start, end) {
			if isFreeDiscount(rule.Discount) {
				addFree(end)
			}
			if is2XDiscount(rule.Discount) {
				mult = 2
			}
		}
	}

	if msf := status.MallSingleFree; msf != nil && msf.Status == "ONGOING" {
		start, err := parseOptionalTime(msf.StartDate, loc)
		if err != nil {
			return false, 0, time.Time{}, fmt.Errorf("invalid mallSingleFree.startDate: %w", err)
		}
		end, err := parseOptionalTime(msf.EndDate, loc)
		if err != nil {
			return false, 0, time.Time{}, fmt.Errorf("invalid mallSingleFree.endDate: %w", err)
		}
		if end.IsZero() {
			return false, 0, time.Time{}, errors.New("ONGOING mallSingleFree missing endDate")
		}
		if isActiveWindow(now, start, end) {
			addFree(end)
		}
	}

	return free, mult, freeUntil, nil
}

func isFreeDiscount(d string) bool { return d == "FREE" || d == "_2X_FREE" }
func is2XDiscount(d string) bool   { return d == "_2X_FREE" || d == "_2X" || d == "_2X_PERCENT_50" }

func isActiveWindow(now, start, end time.Time) bool {
	if !start.IsZero() && now.Before(start) {
		return false
	}
	if !end.IsZero() && !end.After(now) {
		return false
	}
	return true
}

func (c *Client) newRequest(ctx context.Context, method, endpoint string, body io.Reader) (*http.Request, error) {
	ep, err := url.Parse(endpoint)
	if err != nil || ep.IsAbs() || ep.Host != "" {
		return nil, fmt.Errorf("mteam: invalid endpoint %q", endpoint)
	}
	u := *c.baseURL
	u.Path = strings.TrimRight(c.baseURL.Path, "/") + ep.Path
	u.RawQuery = ep.RawQuery
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", c.apiKey)
	return req, nil
}

func readResponse(resp *http.Response) ([]byte, error) {
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponseBytes {
		return nil, errors.New("response exceeds 16 MiB limit")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return data, nil
}

func rateLimitError(payload []byte) error {
	var env envelope
	if json.Unmarshal(payload, &env) != nil {
		return nil
	}
	code, err := parseCode(env.Code)
	if err != nil || code != apiCodeRateLimited {
		return nil
	}
	return fmt.Errorf("API error %d: %s", code, env.Message)
}

func decodeEnvelope(payload []byte, out any) error {
	var env envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	code, err := parseCode(env.Code)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("API error %d: %s", code, env.Message)
	}
	if isNullJSON(env.Data) {
		return errors.New("missing response data")
	}
	return json.Unmarshal(env.Data, out)
}

func checkDownloadAPIError(payload []byte) error {
	var env envelope
	if json.Unmarshal(payload, &env) != nil {
		return nil
	}
	code, err := parseCode(env.Code)
	if err != nil || code == 0 {
		return nil
	}
	if code == 1 && env.Message == "相同種子當天最多下載10次" {
		return ErrTorrentDownloadLimit
	}
	return &DownloadRefusedError{Code: code}
}

func parseCode(raw json.RawMessage) (int64, error) {
	if isNullJSON(raw) {
		return 0, errors.New("missing response code")
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = strings.TrimSpace(string(raw))
	}
	code, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid response code %q", text)
	}
	return code, nil
}

func parseOptionalTime(raw json.RawMessage, loc *time.Location) (time.Time, error) {
	if isNullJSON(raw) {
		return time.Time{}, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return time.Time{}, err
	}
	if text == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, text); err == nil {
		return t, nil
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", text, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid timestamp %q", text)
	}
	return t, nil
}

func isNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		clone := *ue
		clone.URL = "<redacted>"
		return &clone
	}
	return err
}

type envelope struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type searchRequest struct {
	PageNumber    int      `json:"pageNumber"`
	PageSize      int      `json:"pageSize"`
	Mode          string   `json:"mode"`
	Discount      string   `json:"discount,omitempty"`
	Categories    []string `json:"categories,omitempty"`
	Teams         []string `json:"teams,omitempty"`
	SortField     string   `json:"sortField"`
	SortDirection string   `json:"sortDirection"`
}

type rawTorrent struct {
	ID     stringOrNumber `json:"id"`
	Name   string         `json:"name"`
	Size   stringOrNumber `json:"size"`
	Status rawStatus      `json:"status"`
}

type rawStatus struct {
	Discount        string          `json:"discount"`
	DiscountEndTime json.RawMessage `json:"discountEndTime"`
	Seeders         stringOrNumber  `json:"seeders"`
	Leechers        stringOrNumber  `json:"leechers"`
	PromotionRule   *rawPromoRule   `json:"promotionRule"`
	MallSingleFree  *rawSingleFree  `json:"mallSingleFree"`
}

type rawPromoRule struct {
	Discount   string           `json:"discount"`
	StartTime  json.RawMessage  `json:"startTime"`
	EndTime    json.RawMessage  `json:"endTime"`
	Categories []stringOrNumber `json:"categories"`
	Teams      []stringOrNumber `json:"teams"`
}

type rawSingleFree struct {
	Status    string          `json:"status"`
	StartDate json.RawMessage `json:"startDate"`
	EndDate   json.RawMessage `json:"endDate"`
}

type stringOrNumber string

func (v *stringOrNumber) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("unexpected null")
	}
	var s string
	if json.Unmarshal(data, &s) == nil {
		*v = stringOrNumber(s)
		return nil
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&num); err != nil {
		return err
	}
	*v = stringOrNumber(num.String())
	return nil
}

func (v stringOrNumber) Int64(field string) (int64, error) {
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid %s %q", field, string(v))
	}
	return n, nil
}

func stringList(values []stringOrNumber) []string {
	var out []string
	for _, v := range values {
		if s := strings.TrimSpace(string(v)); s != "" {
			out = append(out, s)
		}
	}
	return out
}
