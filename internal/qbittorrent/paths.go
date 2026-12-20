package qbittorrent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// Storage describes the destination of one batch of additions.
type Storage struct {
	PreallocateAll bool
	SavePath       string
	DownloadPath   string
	layout         string
}

// Storage resolves the same category and path options used by Add.
func (c *Client) Storage(ctx context.Context, category, savePath string) (Storage, error) {
	var categories map[string]Category
	if category != "" {
		var err error
		categories, err = c.Categories(ctx)
		if err != nil {
			return Storage{}, err
		}
		if _, ok := categories[category]; !ok {
			return Storage{}, fmt.Errorf("qBittorrent category %q does not exist", category)
		}
	}
	payload, err := c.get(ctx, "app/preferences", nil)
	if err != nil {
		return Storage{}, err
	}
	var prefs struct {
		PreallocateAll *bool  `json:"preallocate_all"`
		SavePath       string `json:"save_path"`
		TempPath       string `json:"temp_path"`
		TempEnabled    bool   `json:"temp_path_enabled"`
		ManualCategory bool   `json:"use_category_paths_in_manual_mode"`
		Layout         string `json:"torrent_content_layout"`
	}
	if err := json.Unmarshal(payload, &prefs); err != nil {
		return Storage{}, fmt.Errorf("decode preferences response: %w", err)
	}
	if prefs.PreallocateAll == nil {
		return Storage{}, errors.New("qBittorrent preferences response lacks preallocate_all")
	}

	save, temp, enabled := prefs.SavePath, prefs.TempPath, prefs.TempEnabled
	if category != "" && (savePath == "" || prefs.ManualCategory) {
		var current, inheritedDir string
		for part := range strings.SplitSeq(category, "/") {
			current = path.Join(current, part)
			cat := categories[current]
			// Implicit save paths extend the parent. Explicit relative
			// paths start at the global save directory.
			if cat.SavePath == "" {
				save = path.Join(save, part)
			} else {
				save = resolvePath(prefs.SavePath, cat.SavePath)
			}
			// Only the leaf inherits a custom download directory. Implicit
			// intermediate directories use their own category name.
			var dir string
			switch option := cat.DownloadPath.(type) {
			case nil:
				if current == category {
					dir = inheritedDir
				}
			case bool:
				enabled = option
				inheritedDir = ""
			case string:
				enabled = true
				dir = option
				inheritedDir = option
			default:
				return Storage{}, fmt.Errorf("invalid download path for category %q", current)
			}
			temp = resolvePath(temp, cmp.Or(dir, part))
		}
	}
	if savePath != "" {
		save = resolvePath(save, strings.TrimSpace(savePath))
		if !enabled {
			temp = prefs.TempPath
		}
		enabled = prefs.TempEnabled
	}
	if !enabled {
		temp = ""
	}
	return Storage{PreallocateAll: *prefs.PreallocateAll, SavePath: save, DownloadPath: temp, layout: prefs.Layout}, nil
}

func resolvePath(base, dir string) string {
	if path.IsAbs(dir) {
		return path.Clean(dir)
	}
	return path.Join(base, dir)
}

// PathIndex tracks files across categories and within one batch. A shared
// directory is fine as long as the torrents write different files.
type PathIndex map[string]string

func NewPathIndex(torrents []Torrent) (PathIndex, error) {
	owners := make(PathIndex)
	for _, t := range torrents {
		if t.SavePath == "" || len(t.Files) == 0 {
			return nil, fmt.Errorf("qBittorrent omitted file paths for torrent %s", t.Hash)
		}
		for _, name := range t.Files {
			if !fs.ValidPath(name) || name == "." {
				return nil, fmt.Errorf("invalid path %q for torrent %s", name, t.Hash)
			}
			owners[path.Join(t.SavePath, name)] = t.Hash
			if t.DownloadPath != "" {
				owners[path.Join(t.DownloadPath, name)] = t.Hash
			}
		}
	}
	return owners, nil
}

// Reserve checks all files before reserving any. A rejected candidate must
// leave every other path available to later candidates.
func (owners PathIndex) Reserve(s Storage, files []string, owner string) string {
	// qBittorrent uses Qt's MIME database to strip a possibly compound
	// extension (e.g. .tar.gz). Check each possible stem for a single file.
	if s.layout == "Subfolder" && len(files) == 1 && !strings.Contains(files[0], "/") {
		name := files[0]
		files = nil
		for i, c := range name {
			if c == '.' {
				files = append(files, path.Join(name[:i], name))
			}
		}
		if len(files) == 0 {
			files = []string{path.Join(name, name)}
		}
	}
	paths := make([]string, 0, len(files))
	for _, name := range files {
		if s.layout == "NoSubfolder" {
			if _, rest, ok := strings.Cut(name, "/"); ok {
				name = rest
			}
		}
		paths = append(paths, path.Join(s.SavePath, name))
		if s.DownloadPath != "" {
			paths = append(paths, path.Join(s.DownloadPath, name))
		}
	}
	for _, file := range paths {
		if existing, ok := owners[file]; ok {
			return fmt.Sprintf("path conflict: %q already used by %s", file, existing)
		}
	}
	for _, file := range paths {
		owners[file] = owner
	}
	return ""
}
