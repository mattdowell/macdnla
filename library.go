package main

import (
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type mediaKind int

const (
	kindOther mediaKind = iota
	kindVideo
	kindAudio
	kindImage
)

type mimeInfo struct {
	mime string
	kind mediaKind
}

// Supported containers. The client still has to support the codec inside;
// this server does not transcode.
var mimeTypes = map[string]mimeInfo{
	".mp4":  {"video/mp4", kindVideo},
	".m4v":  {"video/mp4", kindVideo},
	".mov":  {"video/quicktime", kindVideo},
	".mkv":  {"video/x-matroska", kindVideo},
	".webm": {"video/webm", kindVideo},
	".avi":  {"video/x-msvideo", kindVideo},
	".mpg":  {"video/mpeg", kindVideo},
	".mpeg": {"video/mpeg", kindVideo},
	".ts":   {"video/mp2t", kindVideo},
	".m2ts": {"video/mp2t", kindVideo},
	".mts":  {"video/mp2t", kindVideo},
	".wmv":  {"video/x-ms-wmv", kindVideo},
	".flv":  {"video/x-flv", kindVideo},
	".3gp":  {"video/3gpp", kindVideo},
	".ogv":  {"video/ogg", kindVideo},

	".mp3":  {"audio/mpeg", kindAudio},
	".m4a":  {"audio/mp4", kindAudio},
	".aac":  {"audio/aac", kindAudio},
	".flac": {"audio/flac", kindAudio},
	".wav":  {"audio/wav", kindAudio},
	".aiff": {"audio/aiff", kindAudio},
	".aif":  {"audio/aiff", kindAudio},
	".ogg":  {"audio/ogg", kindAudio},
	".oga":  {"audio/ogg", kindAudio},
	".opus": {"audio/ogg", kindAudio},
	".wma":  {"audio/x-ms-wma", kindAudio},

	".jpg":  {"image/jpeg", kindImage},
	".jpeg": {"image/jpeg", kindImage},
	".png":  {"image/png", kindImage},
	".gif":  {"image/gif", kindImage},
	".webp": {"image/webp", kindImage},
	".bmp":  {"image/bmp", kindImage},
	".heic": {"image/heic", kindImage},
	".tif":  {"image/tiff", kindImage},
	".tiff": {"image/tiff", kindImage},
}

type node struct {
	ID       string
	ParentID string
	Name     string
	Path     string
	IsDir    bool
	Class    string
	MIME     string
	Size     int64
	Children []*node
}

type counts struct {
	Folders int
	Videos  int
	Audio   int
	Images  int
}

type library struct {
	mu        sync.RWMutex
	root      *node
	byID      map[string]*node
	folder    string
	counts    counts
	updateID  uint32
	scannedAt time.Time
}

func newLibrary() *library {
	root := &node{
		ID:       "0",
		ParentID: "-1",
		Name:     "Media",
		IsDir:    true,
		Class:    "object.container.storageFolder",
	}
	return &library{
		root:      root,
		byID:      map[string]*node{"0": root},
		updateID:  1,
		scannedAt: time.Now(),
	}
}

// Rescan rebuilds the tree from disk. The new tree replaces the old one only
// after the walk finishes, so browsing stays responsive during a scan.
func (l *library) Rescan(folder string) (counts, error) {
	info, err := os.Stat(folder)
	if err != nil {
		return counts{}, fmt.Errorf("cannot read folder: %w", err)
	}
	if !info.IsDir() {
		return counts{}, errors.New("not a folder")
	}

	rootName := filepath.Base(folder)
	if rootName == "" || rootName == "/" || rootName == "." {
		rootName = "Media"
	}
	root := &node{
		ID:       "0",
		ParentID: "-1",
		Name:     rootName,
		Path:     folder,
		IsDir:    true,
		Class:    "object.container.storageFolder",
	}
	byID := map[string]*node{"0": root}
	var c counts

	var walk func(dir *node, rel string, depth int)
	walk = func(dir *node, rel string, depth int) {
		entries, err := os.ReadDir(dir.Path)
		if err != nil {
			return
		}
		var dirs, files []*node
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(dir.Path, name)
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}

			if entry.IsDir() {
				if depth >= 32 {
					continue
				}
				child := &node{
					ID:       objectID(childRel),
					ParentID: dir.ID,
					Name:     name,
					Path:     full,
					IsDir:    true,
					Class:    "object.container.storageFolder",
				}
				walk(child, childRel, depth+1)
				if len(child.Children) > 0 { // hide folders with no playable media
					byID[child.ID] = child
					dirs = append(dirs, child)
					c.Folders++
				}
				continue
			}

			if entry.Type()&os.ModeSymlink != 0 {
				continue // avoids loops; symlinked libraries should be addressed directly
			}
			fi, err := entry.Info()
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			mime, kind := classify(name)
			if kind == kindOther {
				continue
			}
			child := &node{
				ID:       objectID(childRel),
				ParentID: dir.ID,
				Name:     name,
				Path:     full,
				Class:    classFor(kind),
				MIME:     mime,
				Size:     fi.Size(),
			}
			byID[child.ID] = child
			files = append(files, child)
			switch kind {
			case kindVideo:
				c.Videos++
			case kindAudio:
				c.Audio++
			case kindImage:
				c.Images++
			}
		}
		sortByName(dirs)
		sortByName(files)
		dir.Children = append(dirs, files...)
	}
	walk(root, "", 0)

	l.mu.Lock()
	l.root = root
	l.byID = byID
	l.folder = folder
	l.counts = c
	l.updateID++
	l.scannedAt = time.Now()
	l.mu.Unlock()
	return c, nil
}

func (l *library) Folder() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.folder
}

func (l *library) UpdateID() uint32 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.updateID
}

func (l *library) Stats() (string, counts, time.Time) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.folder, l.counts, l.scannedAt
}

func (l *library) Get(id string) *node {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.byID[id]
}

func (l *library) Children(id string) []*node {
	l.mu.RLock()
	defer l.mu.RUnlock()
	n := l.byID[id]
	if n == nil || !n.IsDir {
		return nil
	}
	out := make([]*node, len(n.Children))
	copy(out, n.Children)
	return out
}

func (l *library) Search(containerID, criteria string) []*node {
	l.mu.RLock()
	defer l.mu.RUnlock()
	start := l.byID[containerID]
	if start == nil || !start.IsDir {
		return nil
	}
	classPrefix, terms := parseSearchCriteria(criteria)
	var out []*node
	var walk func(n *node)
	walk = func(n *node) {
		for _, child := range n.Children {
			if searchMatch(child, classPrefix, terms) {
				out = append(out, child)
			}
			if child.IsDir {
				walk(child)
			}
		}
	}
	walk(start)
	return out
}

func classify(name string) (string, mediaKind) {
	info, ok := mimeTypes[strings.ToLower(filepath.Ext(name))]
	if !ok {
		return "", kindOther
	}
	return info.mime, info.kind
}

func classFor(kind mediaKind) string {
	switch kind {
	case kindVideo:
		return "object.item.videoItem"
	case kindAudio:
		return "object.item.audioItem.musicTrack"
	case kindImage:
		return "object.item.imageItem.photo"
	default:
		return "object.item"
	}
}

// objectID hashes the path relative to the shared folder. IDs therefore stay
// stable across refreshes for files that did not move.
func objectID(rel string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(rel))
	return strconv.FormatUint(h.Sum64(), 16)
}

func sortByName(items []*node) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := strings.ToLower(items[i].Name), strings.ToLower(items[j].Name)
		if a == b {
			return items[i].Name < items[j].Name
		}
		return a < b
	})
}

func parseSearchCriteria(criteria string) (classPrefix string, terms []string) {
	criteria = strings.TrimSpace(criteria)
	if criteria == "" || criteria == "*" {
		return "", nil
	}
	var quoted []string
	var current strings.Builder
	inQuote := false
	for _, r := range criteria {
		switch {
		case r == '"':
			if inQuote {
				quoted = append(quoted, current.String())
				current.Reset()
			}
			inQuote = !inQuote
		case inQuote:
			current.WriteRune(r)
		}
	}
	for _, q := range quoted {
		if strings.HasPrefix(q, "object.") {
			if classPrefix == "" {
				classPrefix = q
			}
			continue
		}
		if t := strings.ToLower(strings.TrimSpace(q)); t != "" {
			terms = append(terms, t)
		}
	}
	return classPrefix, terms
}

func searchMatch(n *node, classPrefix string, terms []string) bool {
	if classPrefix != "" && !strings.HasPrefix(n.Class, classPrefix) {
		return false
	}
	name := strings.ToLower(n.Name)
	for _, term := range terms {
		if !strings.Contains(name, term) {
			return false
		}
	}
	return true
}

// uniqueMIMEs returns the MIME types this server can produce, sorted.
func uniqueMIMEs() []string {
	seen := make(map[string]bool, len(mimeTypes))
	var out []string
	for _, info := range mimeTypes {
		if !seen[info.mime] {
			seen[info.mime] = true
			out = append(out, info.mime)
		}
	}
	sort.Strings(out)
	return out
}
