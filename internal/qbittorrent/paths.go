package qbittorrent

import (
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

	save, temp, enabled := cleanServerPath(prefs.SavePath), cleanServerPath(prefs.TempPath), prefs.TempEnabled
	if category != "" && (savePath == "" || prefs.ManualCategory) {
		var current, inheritedDir string
		for part := range strings.SplitSeq(category, "/") {
			current = path.Join(current, part)
			cat := categories[current]
			// Implicit save paths extend the parent. Explicit relative
			// paths start at the global save directory.
			if cat.SavePath == "" {
				save = joinServerPath(save, part)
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
			if dir == "" {
				temp = joinServerPath(temp, part)
			} else {
				temp = resolvePath(prefs.TempPath, dir)
			}
		}
	}
	if savePath != "" {
		save = resolvePath(save, strings.TrimSpace(savePath))
		if !enabled {
			temp = cleanServerPath(prefs.TempPath)
		}
		enabled = prefs.TempEnabled
	}
	if !enabled {
		temp = ""
	}
	return Storage{PreallocateAll: *prefs.PreallocateAll, SavePath: save, DownloadPath: temp, layout: prefs.Layout}, nil
}

func resolvePath(base, dir string) string {
	if isAbsServerPath(dir) {
		return cleanServerPath(dir)
	}
	return joinServerPath(base, dir)
}

func cleanServerPath(p string) string {
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///") {
		return "/" + path.Clean(p[1:])
	}
	clean := path.Clean(p)
	if len(clean) == 2 && isDrivePrefix(p) {
		return clean + "/"
	}
	return clean
}

func joinServerPath(base, elem string) string {
	base = cleanServerPath(base)
	elem = cleanServerPath(elem)
	if base == "" {
		return elem
	}
	if elem == "" || elem == "." {
		return base
	}
	if strings.HasPrefix(base, "//") {
		return "/" + path.Join(base[1:], elem)
	}
	return path.Join(base, elem)
}

func isAbsServerPath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return true
	}
	return isDrivePrefix(p) && len(p) >= 3 && (p[2] == '/' || p[2] == '\\')
}

func isDrivePrefix(p string) bool {
	return len(p) >= 2 &&
		((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		p[1] == ':'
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
		for _, rawName := range t.Files {
			name := strings.ReplaceAll(rawName, "\\", "/")
			if !fs.ValidPath(name) || name == "." {
				return nil, fmt.Errorf("invalid path %q for torrent %s", rawName, t.Hash)
			}
			owners[joinServerPath(t.SavePath, name)] = t.Hash
			if t.DownloadPath != "" {
				owners[joinServerPath(t.DownloadPath, name)] = t.Hash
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
			if c == '.' && i > 0 {
				files = append(files, path.Join(name[:i], name))
			}
		}
		if len(files) == 0 {
			files = []string{path.Join(name, name)}
		}
	}
	paths := make([]string, 0, len(files))
	for _, rawName := range files {
		name := strings.ReplaceAll(rawName, "\\", "/")
		if s.layout == "NoSubfolder" {
			if _, rest, ok := strings.Cut(name, "/"); ok {
				name = rest
			}
		}
		paths = append(paths, joinServerPath(s.SavePath, name))
		if s.DownloadPath != "" {
			paths = append(paths, joinServerPath(s.DownloadPath, name))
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
