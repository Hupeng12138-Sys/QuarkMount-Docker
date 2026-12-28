package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

const indexFile = ".quarkmount-index.json"

func report(v ...any)        { fmt.Fprintln(os.Stderr, v...) }
func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func atomicWrite(dir *os.Root, name string, b []byte, mode os.FileMode) error {
	var salt [12]byte
	rand.Read(salt[:])
	tmp := ".tmp-" + hex.EncodeToString(salt[:])
	f, e := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer dir.Remove(tmp)
	if _, e = f.Write(b); e == nil {
		e = f.Chmod(mode)
	}
	if err := f.Close(); e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	return dir.Rename(tmp, name)
}
func fileHash(dir *os.Root, p string) (string, error) {
	st, e := dir.Lstat(p)
	if errors.Is(e, os.ErrNotExist) {
		return "", nil
	}
	if e != nil {
		return "", e
	}
	if !st.Mode().IsRegular() || st.Size() > 2048 {
		return "foreign", nil
	}
	b, e := dir.ReadFile(p)
	if e != nil {
		return "", e
	}
	return digest(b), nil
}

type catalog struct {
	Files       map[string]string
	Scope       string
	Videos      map[string]string
	Items       []mediaItem
	VideoTrails map[string][]string
}

func readIndex(dir *os.Root) (map[string]string, error) {
	state, e := readCatalog(dir)
	return state.Files, e
}
func readCatalog(dir *os.Root) (catalog, error) {
	f, e := dir.Open(indexFile)
	if errors.Is(e, os.ErrNotExist) {
		return catalog{Files: map[string]string{}}, nil
	}
	if e != nil {
		return catalog{}, e
	}
	defer f.Close()
	var state catalog
	if e = json.NewDecoder(io.LimitReader(f, 64<<20)).Decode(&state); e != nil || state.Files == nil {
		return catalog{}, errors.New("媒体索引无法读取")
	}
	for p, h := range state.Files {
		if !strings.HasSuffix(p, ".strm") || strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.HasPrefix(p, "../") || len(h) != 64 {
			return catalog{}, errors.New("无效媒体索引")
		}
	}
	return state, nil
}

// Bind a saved map to this account, root and playback key. Refreshing rotating
// web cookies must not change the binding. Other explicit credential changes do.
func (l *Library) scope() string {
	d := l.drive
	identity := ""
	if d.mobile != nil {
		identity = "android\x00" + d.mobile.Params.Encode()
	} else {
		d.lock.RLock()
		cookie := d.cookie
		d.lock.RUnlock()
		var parts []string
		for _, part := range strings.Split(cookie, ";") {
			part = strings.TrimSpace(part)
			name, _, _ := strings.Cut(part, "=")
			if name != "__puus" && name != "__pus" && part != "" {
				parts = append(parts, part)
			}
		}
		sort.Strings(parts)
		identity = "web\x00" + strings.Join(parts, ";")
		if len(parts) == 0 {
			identity = "web\x00" + cookie
		}
	}
	mac := hmac.New(sha256.New, l.conf.Key)
	mac.Write([]byte(l.root + "\x00" + l.epoch + "\x00" + identity))
	return hex.EncodeToString(mac.Sum(nil))
}
func (l *Library) restore(folder string) error {
	dir, e := os.OpenRoot(folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	state, e := readCatalog(dir)
	if e != nil {
		return e
	}
	if state.Scope == "" || state.Scope != l.scope() {
		return nil
	}
	videos := map[string]string{}
	trails := map[string][]string{}
	for token, id := range state.Videos {
		if !validID.MatchString(id) || token != l.token(id) {
			return malformed
		}
		trail, known := state.VideoTrails[token]
		if !l.playbackPermitted(trail, known) {
			continue
		}
		videos[token] = id
		if known {
			trails[token] = trail
		}
	}
	var items []mediaItem
	for _, m := range state.Items {
		if _, ok := state.Files[m.Path]; !ok {
			return malformed
		}
		if _, ok := state.Videos[m.Token]; !ok {
			return malformed
		}
		if _, ok := videos[m.Token]; !ok {
			continue
		}
		if trail, known := trails[m.Token]; known {
			m.Trail = trail
		}
		items = append(items, m)
	}
	l.mu.Lock()
	l.videos = videos
	l.videoTrails = trails
	l.mu.Unlock()
	if l.panel != nil {
		l.panel.publish(items, state.Files, 0)
	}
	return nil
}
func (l *Library) sync(ctx context.Context, folder string) (int, int, error) {
	selection := l.selection()
	if len(selection.Folders) == 0 {
		return 0, 0, nil
	}
	dir, e := os.OpenRoot(folder)
	if e != nil {
		return 0, 0, e
	}
	defer dir.Close()
	old, e := readIndex(dir)
	if e != nil {
		return 0, 0, e
	}
	pending := map[string]string{}
	var items []mediaItem
	active := map[string]string{}
	activeTrails := map[string][]string{}
	type job struct {
		fid, prefix string
		trail       []string
	}
	var queue []job
	seen := map[string]bool{}
	for _, root := range selection.Folders {
		if !seen[root.ID] {
			queue = append(queue, job{root.ID, root.Path, stepIDs(root.Trail)})
			seen[root.ID] = true
		}
	}
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		j := queue[0]
		queue = queue[1:]
		entries, err := l.drive.list(ctx, j.fid, false)
		if err != nil {
			return 0, 0, err
		}
		for i, v := range l.projectAt(entries, j.trail) {
			if ctx.Err() != nil {
				return 0, 0, ctx.Err()
			}
			if v.Name == "" || v.Name == "." || v.Name == ".." || strings.ContainsAny(v.Name, "/\x00") {
				return 0, 0, malformed
			}
			p := path.Join(j.prefix, v.Name)
			if !v.File {
				if !seen[v.ID] {
					queue = append(queue, job{v.ID, p, appendTrail(j.trail, v.ID)})
					seen[v.ID] = true
				}
				continue
			}
			if v.Inline != "" {
				if l.panel != nil {
					items = append(items, mediaItem{Path: p, Name: entries[i].Name, Size: entries[i].Size, Updated: entries[i].Updated, Token: l.token(v.ID), Trail: append([]string(nil), j.trail...)})
				}
				pending[p] = v.Inline
				active[l.token(v.ID)] = v.ID
				activeTrails[l.token(v.ID)] = append([]string(nil), j.trail...)
			}
		}
		if l.panel != nil {
			l.panel.progress(len(pending))
		}
		if len(queue) > 0 {
			select {
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			case <-time.After(350 * time.Millisecond):
			}
		}
	}
	if l.panel != nil {
		l.panel.selectionCommit.Lock()
		defer l.panel.selectionCommit.Unlock()
	}
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
	next := map[string]string{}
	changed := 0
	conflicts := 0
	for p, link := range pending {
		if ctx.Err() != nil {
			return len(pending), changed, ctx.Err()
		}
		if e = dir.MkdirAll(path.Dir(p), 0755); e != nil {
			return len(pending), changed, e
		}
		b := []byte(link)
		hash := digest(b)
		existing, err := fileHash(dir, p)
		if err != nil {
			return len(pending), changed, err
		}
		if existing != hash {
			if existing != "" && old[p] != existing {
				conflicts++
				continue
			}
			if err = atomicWrite(dir, p, b, 0644); err != nil {
				return len(pending), changed, err
			}
			changed++
		}
		next[p] = hash
	}
	for p, h := range old {
		if ctx.Err() != nil {
			return len(pending), changed, ctx.Err()
		}
		if _, exists := pending[p]; exists {
			continue
		}
		if !selection.managesPath(p) {
			next[p] = h
			continue
		}
		existing, err := fileHash(dir, p)
		if err != nil {
			return len(pending), changed, err
		}
		if h == existing {
			if err = dir.Remove(p); err != nil {
				return len(pending), changed, err
			}
		}
	}
	if conflicts > 0 {
		report("跳过用户文件或已编辑文件", conflicts)
	}
	filtered := make([]mediaItem, 0, len(items))
	for _, m := range items {
		if _, ok := next[m.Path]; ok {
			filtered = append(filtered, m)
		}
	}
	if ctx.Err() != nil {
		return len(pending), changed, ctx.Err()
	}
	state, e := json.Marshal(catalog{Files: next, Scope: l.scope(), Videos: active, Items: filtered, VideoTrails: activeTrails})
	if e == nil {
		e = atomicWrite(dir, indexFile, state, 0600)
	}
	if e == nil {
		l.mu.Lock()
		l.videos = active
		l.videoTrails = activeTrails
		l.mu.Unlock()
		if l.panel != nil {
			l.panel.publish(filtered, next, conflicts)
		}
	}
	return len(pending), changed, e
}
