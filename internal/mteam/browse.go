package mteam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const commentPageSize = 50

// KeywordSearchOptions configures a search request on M-Team.
type KeywordSearchOptions struct {
	Keyword       string   // Optional search query.
	Mode          string   // Defaults to client mode when empty.
	Categories    []string // Optional M-Team category IDs.
	Discount      string   // Optional M-Team discount filter (e.g. FREE, _2X_FREE).
	SortField     string   // Optional M-Team sort field (e.g. SEEDERS, LEECHERS, SIZE, CREATED_DATE).
	SortDirection string   // Optional sort direction: ASC or DESC.
	PageNumber    int      // Defaults to 1 when zero.
	PageSize      int      // Defaults to client pageSize when zero.
}

// RawPost sends a JSON POST to an M-Team API endpoint and returns the raw
// unwrapped data payload.
func (c *Client) RawPost(ctx context.Context, endpoint string, body []byte) (json.RawMessage, error) {
	if err := validateRawEndpoint(endpoint); err != nil {
		return nil, err
	}
	if len(body) == 0 {
		body = []byte("{}")
	}
	if !json.Valid(body) {
		return nil, errors.New("mteam: request body must be valid JSON")
	}
	payload, err := c.postRetry(ctx, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("mteam: POST %s: %w", endpoint, err)
	}
	var raw json.RawMessage
	if err := decodeEnvelope(payload, &raw); err != nil {
		return nil, fmt.Errorf("mteam: POST %s: %w", endpoint, err)
	}
	return raw, nil
}

// RawPostForm sends a form-encoded POST to an M-Team API endpoint and returns
// the raw unwrapped data payload.
func (c *Client) RawPostForm(ctx context.Context, endpoint string, form url.Values) (json.RawMessage, error) {
	if err := validateRawEndpoint(endpoint); err != nil {
		return nil, err
	}
	payload, err := c.postFormRetry(ctx, endpoint, form)
	if err != nil {
		return nil, fmt.Errorf("mteam: POST %s: %w", endpoint, err)
	}
	var raw json.RawMessage
	if err := decodeEnvelope(payload, &raw); err != nil {
		return nil, fmt.Errorf("mteam: POST %s: %w", endpoint, err)
	}
	return raw, nil
}

func validateRawEndpoint(endpoint string) error {
	ep, err := url.Parse(endpoint)
	if err != nil || ep.IsAbs() || ep.Host != "" || !strings.HasPrefix(ep.Path, "/") {
		return fmt.Errorf("mteam: endpoint must be a relative path starting with /, got %q", endpoint)
	}
	clean := path.Clean(ep.Path)
	if clean == "/api/torrent/genDlToken" {
		return errors.New("mteam: refusing raw genDlToken call (use \"swarmfolio mteam download <id>\" instead)")
	}
	return nil
}

// SearchRaw searches M-Team and returns one page of raw torrent JSON objects
// along with totalPages reported by the API.
func (c *Client) SearchRaw(ctx context.Context, opts KeywordSearchOptions) ([]json.RawMessage, int64, error) {
	keyword := strings.TrimSpace(opts.Keyword)
	mode := strings.TrimSpace(opts.Mode)
	if mode == "" {
		mode = c.mode
	}
	sortField := strings.TrimSpace(opts.SortField)
	sortDir := strings.ToUpper(strings.TrimSpace(opts.SortDirection))
	if sortDir != "" {
		if sortField == "" {
			return nil, 0, errors.New("mteam: sort direction requires sort field")
		}
		if sortDir != "ASC" && sortDir != "DESC" {
			return nil, 0, fmt.Errorf("mteam: sort direction must be ASC or DESC, got %q", opts.SortDirection)
		}
	}
	pageNumber := opts.PageNumber
	if pageNumber == 0 {
		pageNumber = 1
	}
	if pageNumber < 1 {
		return nil, 0, fmt.Errorf("mteam: page number must be positive, got %d", pageNumber)
	}
	pageSize := opts.PageSize
	if pageSize == 0 {
		pageSize = c.pageSize
	}
	if pageSize < 1 || pageSize > 200 {
		return nil, 0, fmt.Errorf("mteam: page-size must be in [1, 200], got %d", pageSize)
	}

	body, err := json.Marshal(struct {
		PageNumber    int      `json:"pageNumber"`
		PageSize      int      `json:"pageSize"`
		Mode          string   `json:"mode"`
		Keyword       string   `json:"keyword,omitempty"`
		Categories    []string `json:"categories,omitempty"`
		Discount      string   `json:"discount,omitempty"`
		SortField     string   `json:"sortField,omitempty"`
		SortDirection string   `json:"sortDirection,omitempty"`
	}{
		PageNumber:    pageNumber,
		PageSize:      pageSize,
		Mode:          mode,
		Keyword:       keyword,
		Categories:    opts.Categories,
		Discount:      strings.TrimSpace(opts.Discount),
		SortField:     sortField,
		SortDirection: sortDir,
	})
	if err != nil {
		return nil, 0, err
	}
	payload, err := c.postRetry(ctx, "/api/torrent/search", body)
	if err != nil {
		return nil, 0, fmt.Errorf("mteam: search %q page %d: %w", keyword, pageNumber, err)
	}
	var page struct {
		TotalPages optionalStringOrNumber `json:"totalPages"`
		Data       []json.RawMessage      `json:"data"`
	}
	if err := decodeEnvelope(payload, &page); err != nil {
		return nil, 0, fmt.Errorf("mteam: search %q page %d: %w", keyword, pageNumber, err)
	}
	totalPages, err := page.TotalPages.Int64("totalPages")
	if err != nil {
		return nil, 0, fmt.Errorf("mteam: search %q page %d: %w", keyword, pageNumber, err)
	}
	if page.Data == nil {
		return []json.RawMessage{}, totalPages, nil
	}
	return page.Data, totalPages, nil
}

// RawTorrentID extracts the numeric torrent ID from a raw M-Team torrent JSON object.
func RawTorrentID(raw json.RawMessage) (int64, error) {
	var item struct {
		ID stringOrNumber `json:"id"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return 0, fmt.Errorf("mteam: decode torrent id: %w", err)
	}
	id, err := item.ID.Int64("id")
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("mteam: invalid torrent id %q", item.ID)
	}
	return id, nil
}

// DetailRaw fetches the raw M-Team detail JSON object for one torrent.
func (c *Client) DetailRaw(ctx context.Context, id int64) (json.RawMessage, error) {
	if id <= 0 {
		return nil, fmt.Errorf("mteam: torrent ID must be positive, got %d", id)
	}
	payload, err := c.postFormRetry(ctx, "/api/torrent/detail", url.Values{
		"id": {strconv.FormatInt(id, 10)},
	})
	if err != nil {
		return nil, fmt.Errorf("mteam: detail %d: %w", id, err)
	}
	var raw json.RawMessage
	if err := decodeEnvelope(payload, &raw); err != nil {
		return nil, fmt.Errorf("mteam: detail %d: %w", id, err)
	}
	return raw, nil
}

// FilesRaw fetches the raw M-Team file list JSON payload for one torrent.
func (c *Client) FilesRaw(ctx context.Context, id int64) (json.RawMessage, error) {
	if id <= 0 {
		return nil, fmt.Errorf("mteam: torrent ID must be positive, got %d", id)
	}
	payload, err := c.postFormRetry(ctx, "/api/torrent/files", url.Values{
		"id": {strconv.FormatInt(id, 10)},
	})
	if err != nil {
		return nil, fmt.Errorf("mteam: files %d: %w", id, err)
	}
	var raw json.RawMessage
	if err := decodeEnvelope(payload, &raw); err != nil {
		return nil, fmt.Errorf("mteam: files %d: %w", id, err)
	}
	return raw, nil
}

// CommentsRaw fetches all raw M-Team comment JSON objects for one torrent.
func (c *Client) CommentsRaw(ctx context.Context, id int64) ([]json.RawMessage, error) {
	if id <= 0 {
		return nil, fmt.Errorf("mteam: torrent ID must be positive, got %d", id)
	}
	comments := []json.RawMessage{}
	for page := 1; ; page++ {
		body, err := json.Marshal(struct {
			RelationID string `json:"relationId"`
			Type       string `json:"type"`
			PageNumber int    `json:"pageNumber"`
			PageSize   int    `json:"pageSize"`
		}{
			RelationID: strconv.FormatInt(id, 10),
			Type:       "TORRENT",
			PageNumber: page,
			PageSize:   commentPageSize,
		})
		if err != nil {
			return nil, err
		}
		payload, err := c.postRetry(ctx, "/api/comment/fetchList", body)
		if err != nil {
			return nil, fmt.Errorf("mteam: comments %d page %d: %w", id, page, err)
		}
		var result struct {
			TotalPages optionalStringOrNumber `json:"totalPages"`
			Data       []json.RawMessage      `json:"data"`
		}
		if err := decodeEnvelope(payload, &result); err != nil {
			return nil, fmt.Errorf("mteam: comments %d page %d: %w", id, page, err)
		}
		totalPages, err := result.TotalPages.Int64("totalPages")
		if err != nil {
			return nil, fmt.Errorf("mteam: comments %d page %d: %w", id, page, err)
		}
		comments = append(comments, result.Data...)
		if len(result.Data) == 0 || (totalPages > 0 && int64(page) >= totalPages) || (totalPages == 0 && len(result.Data) < commentPageSize) {
			return comments, nil
		}
	}
}

// CategoriesRaw fetches the raw M-Team category list JSON payload.
func (c *Client) CategoriesRaw(ctx context.Context) (json.RawMessage, error) {
	payload, err := c.postRetry(ctx, "/api/torrent/categoryList", []byte("{}"))
	if err != nil {
		return nil, fmt.Errorf("mteam: category list: %w", err)
	}
	var raw json.RawMessage
	if err := decodeEnvelope(payload, &raw); err != nil {
		return nil, fmt.Errorf("mteam: category list: %w", err)
	}
	return raw, nil
}

type optionalStringOrNumber string

func (v *optionalStringOrNumber) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*v = ""
		return nil
	}
	var inner stringOrNumber
	if err := inner.UnmarshalJSON([]byte(trimmed)); err != nil {
		return err
	}
	*v = optionalStringOrNumber(inner)
	return nil
}

func (v optionalStringOrNumber) Int64(field string) (int64, error) {
	s := strings.TrimSpace(string(v))
	if s == "" {
		return 0, nil
	}
	return stringOrNumber(s).Int64(field)
}
