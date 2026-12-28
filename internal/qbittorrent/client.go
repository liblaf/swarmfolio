// Package qbittorrent implements the qBittorrent Web API surface used by
// Swarmfolio. It deliberately treats unexpected API responses as errors.
package qbittorrent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes int64 = 16 << 20

// InfiniteETASeconds is qBittorrent's 100-day sentinel value representing
// infinite ETA (dlspeed == 0). Note that qBittorrent 5.x can return finite
// ETAs much larger than this sentinel (and larger than time.Duration's ~292y
// int64 nanosecond limit) when average download speed is very small.
const InfiniteETASeconds int64 = 8_640_000

// IsInfiniteETA reports whether seconds is qBittorrent's infinite ETA sentinel.
func IsInfiniteETA(seconds int64) bool {
	return seconds < 0 || seconds == InfiniteETASeconds
}

// Config configures a qBittorrent Web API client. BaseURL is the qBittorrent
// web UI URL; an optional /api/v2 suffix is accepted.
type Config struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// Client is a qBittorrent Web API client.
type Client struct {
	baseURL *url.URL
	origin  string
	apiKey  string
	http    *http.Client
}

// Torrent is qBittorrent's view of one torrent from /api/v2/torrents/info.
type Torrent struct {
	Hash         string
	Name         string
	Size         int64
	AmountLeft   int64
	Progress     float64
	Popularity   float64
	Availability float64
	SeedingTime  time.Duration
	AddedOn      time.Time
	LastActivity time.Time
	ETASeconds   int64
	State        string
	Category     string
	Comment      string
	SavePath     string
	DownloadPath string
	Files        []string
}

// Category is one qBittorrent category from /api/v2/torrents/categories.
type Category struct {
	SavePath     string `json:"savePath"`
	DownloadPath any    `json:"download_path"` // null inherits, false disables, a string sets the path.
}

// AddRequest is the data qBittorrent needs to add one torrent.
type AddRequest struct {
	Metainfo     []byte
	MetainfoName string
	Category     string
	SavePath     string
	AutoTMM      bool
	Stopped      bool
}

// ParseMTeamID parses an exact positive decimal M-Team torrent ID from a
// qBittorrent torrent comment. Non-matching comments return (0, false).
func ParseMTeamID(comment string) (int64, bool) {
	if comment == "" {
		return 0, false
	}
	for _, ch := range comment {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(comment, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// New constructs a client, optionally sending a Bearer API key.
func New(config Config) (*Client, error) {
	if config.BaseURL == "" {
		return nil, errors.New("qBittorrent base URL is required")
	}
	u, err := url.Parse(config.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("invalid qBittorrent base URL %q", config.BaseURL)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/api/v2") {
		u.Path = path.Join("/", u.Path, "api/v2")
	}

	client := config.HTTPClient
	if client == nil {
		client = &http.Client{}
	}
	isolatedClient := *client
	isolatedClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return &Client{
		baseURL: u,
		origin:  (&url.URL{Scheme: u.Scheme, Host: u.Host}).String(),
		apiKey:  config.APIKey,
		http:    &isolatedClient,
	}, nil
}

// Torrents lists all torrents known to qBittorrent.
func (c *Client) Torrents(ctx context.Context, includeFiles bool) ([]Torrent, error) {
	var query url.Values
	if includeFiles {
		query = url.Values{"includeFiles": {"true"}}
	}
	payload, err := c.get(ctx, "torrents/info", query)
	if err != nil {
		return nil, err
	}

	var wire []torrentResponse
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, fmt.Errorf("decode torrents response: %w", err)
	}
	if wire == nil {
		return nil, errors.New("qBittorrent torrents response must be an array, not null")
	}
	torrents := make([]Torrent, 0, len(wire))
	for i, item := range wire {
		t, err := item.torrent()
		if err != nil {
			return nil, fmt.Errorf("qBittorrent torrent[%d]: %w", i, err)
		}
		torrents = append(torrents, t)
	}
	return torrents, nil
}

// Categories returns the qBittorrent categories keyed by name.
func (c *Client) Categories(ctx context.Context) (map[string]Category, error) {
	payload, err := c.get(ctx, "torrents/categories", nil)
	if err != nil {
		return nil, err
	}
	var raw map[string]Category
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("decode categories response: %w", err)
	}
	if raw == nil {
		return nil, errors.New("qBittorrent categories response must be an object, not null")
	}
	return raw, nil
}

// FreeSpace returns qBittorrent's server_state.free_space_on_disk estimate for
// its default download filesystem.
func (c *Client) FreeSpace(ctx context.Context) (int64, error) {
	payload, err := c.get(ctx, "sync/maindata", url.Values{"rid": {"0"}})
	if err != nil {
		return 0, err
	}

	var data struct {
		ServerState *struct {
			FreeSpaceOnDisk *int64 `json:"free_space_on_disk"`
		} `json:"server_state"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		return 0, fmt.Errorf("decode main data response: %w", err)
	}
	if data.ServerState == nil || data.ServerState.FreeSpaceOnDisk == nil {
		return 0, errors.New("qBittorrent main data response lacks server_state.free_space_on_disk")
	}
	if *data.ServerState.FreeSpaceOnDisk < 0 {
		return 0, fmt.Errorf("qBittorrent returned negative free space: %d", *data.ServerState.FreeSpaceOnDisk)
	}
	return *data.ServerState.FreeSpaceOnDisk, nil
}

// ParseMetadata asks qBittorrent for the relative file paths without adding a torrent.
func (c *Client) ParseMetadata(ctx context.Context, metainfo []byte) ([]string, error) {
	payload, err := c.upload(ctx, "torrents/parseMetadata", AddRequest{Metainfo: metainfo}, nil)
	if err != nil {
		return nil, err
	}
	var parsed []struct {
		Info struct {
			Files []struct{ Path string } `json:"files"`
		} `json:"info"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return nil, fmt.Errorf("decode torrent metadata: %w", err)
	}
	if len(parsed) != 1 || len(parsed[0].Info.Files) == 0 {
		return nil, errors.New("expected qBittorrent metadata for one torrent with files")
	}
	files := make([]string, len(parsed[0].Info.Files))
	for i, file := range parsed[0].Info.Files {
		name := strings.ReplaceAll(file.Path, "\\", "/")
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("invalid qBittorrent metadata path %q", file.Path)
		}
		files[i] = name
	}
	return files, nil
}

// Add uploads metainfo to qBittorrent.
func (c *Client) Add(ctx context.Context, request AddRequest) error {
	fields := map[string]string{
		"category": request.Category,
		"autoTMM":  strconv.FormatBool(request.AutoTMM),
		"stopped":  strconv.FormatBool(request.Stopped),
	}
	if request.SavePath != "" {
		fields["savepath"] = request.SavePath
	}
	payload, err := c.upload(ctx, "torrents/add", request, fields)
	if err != nil {
		return err
	}
	return requireMutationAck("torrents/add", payload)
}

func (c *Client) upload(ctx context.Context, endpoint string, request AddRequest, fields map[string]string) ([]byte, error) {
	if len(request.Metainfo) == 0 {
		return nil, errors.New("torrent metainfo is required")
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	name := request.MetainfoName
	if name == "" {
		name = "torrent.torrent"
	}
	part, err := writer.CreateFormFile("torrents", name)
	if err != nil {
		return nil, fmt.Errorf("create metainfo form field: %w", err)
	}
	if _, err := part.Write(request.Metainfo); err != nil {
		return nil, fmt.Errorf("write metainfo form field: %w", err)
	}
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			return nil, fmt.Errorf("write %s form field: %w", key, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("finish multipart request: %w", err)
	}
	return c.request(ctx, http.MethodPost, endpoint, &body, writer.FormDataContentType(), nil)
}

// Delete removes torrents, deleting downloaded files when deleteFiles is true.
func (c *Client) Delete(ctx context.Context, hashes []string, deleteFiles bool) error {
	if err := validateHashes(hashes); err != nil {
		return err
	}
	form := url.Values{
		"hashes":      {strings.Join(hashes, "|")},
		"deleteFiles": {strconv.FormatBool(deleteFiles)},
	}
	payload, err := c.request(ctx, http.MethodPost, "torrents/delete", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", nil)
	if err != nil {
		return err
	}
	return requireMutationAck("torrents/delete", payload)
}

func validateHashes(hashes []string) error {
	if len(hashes) == 0 {
		return errors.New("qBittorrent mutation requires at least one torrent hash")
	}
	for _, hash := range hashes {
		if hash == "" || strings.EqualFold(hash, "all") || strings.Contains(hash, "|") {
			return fmt.Errorf("invalid qBittorrent torrent hash %q", hash)
		}
	}
	return nil
}

func (c *Client) get(ctx context.Context, endpoint string, query url.Values) ([]byte, error) {
	return c.request(ctx, http.MethodGet, endpoint, nil, "", query)
}

func (c *Client) request(ctx context.Context, method, endpoint string, body io.Reader, contentType string, query url.Values) ([]byte, error) {
	u := *c.baseURL
	u.Path = path.Join(c.baseURL.Path, endpoint)
	u.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build qBittorrent request: %w", err)
	}
	request.Header.Set("Origin", c.origin)
	request.Header.Set("Referer", c.origin+"/")
	if c.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("qBittorrent %s %s: %w", method, endpoint, err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read qBittorrent response: %w", err)
	}
	if int64(len(payload)) > maxResponseBytes {
		return nil, errors.New("qBittorrent response exceeds 16 MiB limit")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("qBittorrent returned HTTP %d", response.StatusCode)
	}
	if bytes.Equal(bytes.TrimSpace(payload), []byte("Fails.")) {
		return nil, errors.New("qBittorrent rejected request: Fails")
	}
	return payload, nil
}

func requireMutationAck(endpoint string, payload []byte) error {
	ack := strings.TrimSpace(string(payload))
	if ack == "Ok." || (ack == "" && endpoint != "torrents/add") {
		return nil
	}
	if endpoint == "torrents/add" {
		var result struct {
			SuccessCount *int `json:"success_count"`
			PendingCount int  `json:"pending_count"`
			FailureCount int  `json:"failure_count"`
		}
		if err := json.Unmarshal(payload, &result); err == nil &&
			result.SuccessCount != nil &&
			*result.SuccessCount >= 0 &&
			result.PendingCount >= 0 &&
			(*result.SuccessCount > 0 || result.PendingCount > 0) &&
			result.FailureCount == 0 {
			return nil
		}
	}
	return fmt.Errorf("qBittorrent returned an unexpected successful response for %s", endpoint)
}

type torrentResponse struct {
	Hash         *string                 `json:"hash"`
	Name         *string                 `json:"name"`
	Size         *int64                  `json:"size"`
	AmountLeft   *int64                  `json:"amount_left"`
	Progress     *float64                `json:"progress"`
	Popularity   *float64                `json:"popularity"`
	Availability *float64                `json:"availability"`
	SeedingTime  *int64                  `json:"seeding_time"`
	AddedOn      *int64                  `json:"added_on"`
	LastActivity *int64                  `json:"last_activity"`
	ETA          *int64                  `json:"eta"`
	State        *string                 `json:"state"`
	Category     *string                 `json:"category"`
	Comment      *string                 `json:"comment"`
	SavePath     string                  `json:"save_path"`
	DownloadPath string                  `json:"download_path"`
	Files        []struct{ Name string } `json:"files"`
}

func (r torrentResponse) torrent() (Torrent, error) {
	switch {
	case r.Hash == nil || *r.Hash == "":
		return Torrent{}, errors.New("missing required field \"hash\"")
	case r.Name == nil:
		return Torrent{}, errors.New("missing required field \"name\"")
	case r.Size == nil:
		return Torrent{}, errors.New("missing required field \"size\"")
	case r.AmountLeft == nil:
		return Torrent{}, errors.New("missing required field \"amount_left\"")
	case r.Progress == nil:
		return Torrent{}, errors.New("missing required field \"progress\"")
	case r.Popularity == nil:
		return Torrent{}, errors.New("missing required field \"popularity\" (qBittorrent 5.2+ required)")
	case r.Availability == nil:
		return Torrent{}, errors.New("missing required field \"availability\"")
	case r.SeedingTime == nil:
		return Torrent{}, errors.New("missing required field \"seeding_time\"")
	case r.AddedOn == nil:
		return Torrent{}, errors.New("missing required field \"added_on\"")
	case r.LastActivity == nil:
		return Torrent{}, errors.New("missing required field \"last_activity\"")
	case r.ETA == nil:
		return Torrent{}, errors.New("missing required field \"eta\"")
	case r.State == nil || *r.State == "":
		return Torrent{}, errors.New("missing required field \"state\"")
	case r.Category == nil:
		return Torrent{}, errors.New("missing required field \"category\"")
	case r.Comment == nil:
		return Torrent{}, errors.New("missing required field \"comment\" (qBittorrent 5.2+ required)")
	}
	files := make([]string, len(r.Files))
	for i, file := range r.Files {
		files[i] = file.Name
	}
	seedingSeconds := max(int64(0), *r.SeedingTime)
	return Torrent{
		Hash:         *r.Hash,
		Name:         *r.Name,
		Size:         *r.Size,
		AmountLeft:   *r.AmountLeft,
		Progress:     *r.Progress,
		Popularity:   *r.Popularity,
		Availability: *r.Availability,
		SeedingTime:  time.Duration(seedingSeconds) * time.Second,
		AddedOn:      unixTime(*r.AddedOn),
		LastActivity: unixTime(*r.LastActivity),
		ETASeconds:   *r.ETA,
		State:        *r.State,
		Category:     *r.Category,
		Comment:      *r.Comment,
		SavePath:     r.SavePath,
		DownloadPath: r.DownloadPath,
		Files:        files,
	}, nil
}

func unixTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}
