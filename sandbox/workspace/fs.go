package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxFSFileBytes is the largest blob FS reads. Stat reports the real size
// without opening the blob, so a reader can apply its own lower limits.
const MaxFSFileBytes = 1 << 20

// FS returns the blobs under prefix as a read-only fs.FS whose root is the
// prefix: a snapshot a host placed, read through ws and whatever enforcement
// point ws is wrapped in. Keys are listed once, here, so a key written later
// is not in it. Stat uses the workspace's Sizer. Each opened blob's contents
// are kept, so every later read of it sees the same bytes.
//
// A workspace holds regular files only, so the tree has no links. The run's
// own working directory, which its agent can change, is not a snapshot: a
// host passes a prefix only it writes (ADR 0049, "Readers").
func FS(ctx context.Context, ws Workspace, prefix string) (fs.FS, error) {
	if prefix != "" && !ValidKey(prefix) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidKey, prefix)
	}
	sizer, ok := ws.(Sizer)
	if !ok {
		return nil, ErrSizeUnavailable
	}
	keys, err := ws.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	w := &wsFS{ctx: ctx, ws: ws, sizer: sizer, nodes: map[string]*wsNode{".": {name: ".", dir: true}}}
	for _, k := range keys {
		rel := k
		if prefix != "" {
			if !strings.HasPrefix(k, prefix+"/") {
				continue
			}
			rel = strings.TrimPrefix(k, prefix+"/")
		}
		if !fs.ValidPath(rel) || rel == "." {
			continue
		}
		parent := w.dir(path.Dir(rel))
		if parent == nil {
			continue
		}
		if _, ok := w.nodes[rel]; ok {
			continue
		}
		n := &wsNode{name: path.Base(rel), key: k}
		w.nodes[rel] = n
		parent.children = append(parent.children, n)
	}
	for _, n := range w.nodes {
		sort.Slice(n.children, func(i, j int) bool { return n.children[i].name < n.children[j].name })
	}
	return w, nil
}

type wsFS struct {
	ctx   context.Context
	ws    Workspace
	sizer Sizer
	nodes map[string]*wsNode
	mu    sync.Mutex
}

type wsNode struct {
	name     string
	key      string
	dir      bool
	children []*wsNode

	read     bool
	data     []byte
	size     int64
	sizeOnce sync.Once
	sizeErr  error
	err      error
}

func (w *wsFS) dir(p string) *wsNode {
	if n, ok := w.nodes[p]; ok {
		if !n.dir {
			return nil
		}
		return n
	}
	parent := w.dir(path.Dir(p))
	if parent == nil {
		return nil
	}
	n := &wsNode{name: path.Base(p), dir: true}
	w.nodes[p] = n
	parent.children = append(parent.children, n)
	return n
}

func (w *wsFS) lookup(op, name string) (*wsNode, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	n, ok := w.nodes[name]
	if !ok {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	return n, nil
}

func (w *wsFS) stat(n *wsNode) error {
	if n.dir {
		return nil
	}
	n.sizeOnce.Do(func() {
		n.size, n.sizeErr = w.sizer.Size(w.ctx, n.key)
		if n.sizeErr == nil && n.size < 0 {
			n.sizeErr = fmt.Errorf("workspace: invalid size for %q", n.key)
		}
	})
	return n.sizeErr
}

// load reads a blob once, bounded by the size checked before it opened.
func (w *wsFS) load(n *wsNode) error {
	if err := w.stat(n); err != nil {
		return err
	}
	if n.size > MaxFSFileBytes {
		return fmt.Errorf("larger than %d bytes", MaxFSFileBytes)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if n.read {
		return n.err
	}
	n.read = true
	r, err := w.ws.Read(w.ctx, n.key)
	if err != nil {
		n.err = err
		return err
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(io.LimitReader(r, n.size+1))
	if err != nil {
		n.err = err
		return err
	}
	if int64(len(data)) != n.size {
		n.err = fmt.Errorf("workspace: %q changed size after it was listed", n.key)
		return n.err
	}
	n.data = data
	return nil
}

// Open implements fs.FS.
func (w *wsFS) Open(name string) (fs.File, error) {
	n, err := w.lookup("open", name)
	if err != nil {
		return nil, err
	}
	if !n.dir {
		if err := w.load(n); err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: err}
		}
	}
	return &wsFile{w: w, path: name, node: n, r: bytes.NewReader(n.data)}, nil
}

// Stat implements fs.StatFS without reading file contents.
func (w *wsFS) Stat(name string) (fs.FileInfo, error) {
	n, err := w.lookup("stat", name)
	if err != nil {
		return nil, err
	}
	if err := w.stat(n); err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	return wsInfo{n}, nil
}

// ReadDir implements fs.ReadDirFS.
func (w *wsFS) ReadDir(name string) ([]fs.DirEntry, error) {
	n, err := w.lookup("readdir", name)
	if err != nil {
		return nil, err
	}
	if !n.dir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	out := make([]fs.DirEntry, len(n.children))
	for i, c := range n.children {
		out[i] = wsEntry{w, c}
	}
	return out, nil
}

// wsEntry is a directory entry that does not read its file to list it.
type wsEntry struct {
	w *wsFS
	n *wsNode
}

func (e wsEntry) Name() string { return e.n.name }
func (e wsEntry) IsDir() bool  { return e.n.dir }
func (e wsEntry) Type() fs.FileMode {
	if e.n.dir {
		return fs.ModeDir
	}
	return 0
}

// Info returns entry metadata without reading file contents.
func (e wsEntry) Info() (fs.FileInfo, error) {
	if err := e.w.stat(e.n); err != nil {
		return nil, err
	}
	return wsInfo{e.n}, nil
}

type wsInfo struct{ n *wsNode }

func (i wsInfo) Name() string { return i.n.name }
func (i wsInfo) Size() int64  { return i.n.size }
func (i wsInfo) Mode() fs.FileMode {
	if i.n.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (wsInfo) ModTime() time.Time { return time.Time{} }
func (i wsInfo) IsDir() bool      { return i.n.dir }
func (wsInfo) Sys() any           { return nil }

type wsFile struct {
	w     *wsFS
	path  string
	node  *wsNode
	r     *bytes.Reader
	dirAt int
}

func (f *wsFile) Stat() (fs.FileInfo, error) { return wsInfo{f.node}, nil }

func (f *wsFile) Read(p []byte) (int, error) {
	if f.node.dir {
		return 0, &fs.PathError{Op: "read", Path: f.path, Err: errors.New("is a directory")}
	}
	return f.r.Read(p)
}

func (f *wsFile) ReadDir(count int) ([]fs.DirEntry, error) {
	if !f.node.dir {
		return nil, &fs.PathError{Op: "readdir", Path: f.path, Err: errors.New("not a directory")}
	}
	rest := f.node.children[f.dirAt:]
	if count > 0 && len(rest) > count {
		rest = rest[:count]
	}
	out := make([]fs.DirEntry, len(rest))
	for i, c := range rest {
		out[i] = wsEntry{f.w, c}
	}
	f.dirAt += len(rest)
	if count > 0 && len(out) == 0 {
		return nil, io.EOF
	}
	return out, nil
}

func (f *wsFile) Close() error { return nil }

var (
	_ fs.StatFS    = (*wsFS)(nil)
	_ fs.ReadDirFS = (*wsFS)(nil)
)
