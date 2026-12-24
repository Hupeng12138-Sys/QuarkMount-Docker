package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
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
	Files map[string]string
}

func readIndex(dir *os.Root) (map[string]string, error) {
	f, e := dir.Open(indexFile)
	if errors.Is(e, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	var state catalog
	if e = json.NewDecoder(io.LimitReader(f, 64<<20)).Decode(&state); e != nil || state.Files == nil {
		return nil, errors.New("媒体索引无法读取")
	}
	for p, h := range state.Files {
		if !strings.HasSuffix(p, ".strm") || strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.HasPrefix(p, "../") || len(h) != 64 {
			return nil, errors.New("无效媒体索引")
		}
	}
	return state.Files, nil
}
func (l *Library) sync(ctx context.Context, folder string) (int, int, error) {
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
	type job struct{ fid, prefix string }
	queue := []job{{l.root, ""}}
	seen := map[string]bool{l.root: true}
	for len(queue) > 0 {
		j := queue[0]
		queue = queue[1:]
		entries, err := l.drive.list(ctx, j.fid, false)
		if err != nil {
			return 0, 0, err
		}
		for i, v := range l.project(entries) {
			if v.Name == "" || v.Name == "." || v.Name == ".." || strings.ContainsAny(v.Name, "/\x00") {
				return 0, 0, malformed
			}
			p := path.Join(j.prefix, v.Name)
			if !v.File {
				if !seen[v.ID] {
					queue = append(queue, job{v.ID, p})
					seen[v.ID] = true
				}
				continue
			}
			if v.Inline != "" {
				if l.panel != nil {
					items = append(items, mediaItem{Path: p, Name: entries[i].Name, Size: entries[i].Size, Updated: entries[i].Updated, Token: l.token(v.ID)})
				}
				pending[p] = v.Inline
				active[l.token(v.ID)] = v.ID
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
	// Only after a complete remote scan may stale playback links be revoked.
	l.mu.Lock()
	l.videos = active
	l.mu.Unlock()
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
		if _, exists := pending[p]; exists {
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
	state, e := json.Marshal(catalog{Files: next})
	if e == nil {
		e = atomicWrite(dir, indexFile, state, 0600)
	}
	if e == nil && l.panel != nil {
		l.panel.publish(items, next, conflicts)
	}
	return len(pending), changed, e
}
