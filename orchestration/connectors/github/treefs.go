package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/urmzd/humagen-sdk/orchestration/address"
)

// A tree reader reads one commit of a repository as an fs.FS without
// downloading it: one recursive tree read lists every path with its mode and
// size, and a file's bytes are read by its blob id only when the file is
// read. It serves agent/projectcontext.Discover, which stats and opens only
// the few files it recognizes (ADR 0049, "Readers").
//
// The tree is read at a full commit SHA, so every read sees the same bytes. A
// truncated tree is an error, never a partial tree: a manifest built from part
// of a repository would silently miss files. A symbolic link is reported as a
// link (fs.ModeSymlink) and never resolved, and a submodule is left out.

// TreeAPI reads a repository's tree and its blobs.
type TreeAPI interface {
	// Tree returns every entry under the commit sha, recursively.
	Tree(ctx context.Context, ref Ref, sha string) (Tree, error)
	// Blob returns the bytes of the blob with id sha. A blob larger than
	// limit is an error.
	Blob(ctx context.Context, ref Ref, sha string, limit int64) ([]byte, error)
}

// Tree is one commit's tree, as GitHub lists it.
type Tree struct {
	SHA       string      `json:"sha"`
	Truncated bool        `json:"truncated"`
	Entries   []TreeEntry `json:"tree"`
}

// TreeEntry is one path in a tree.
type TreeEntry struct {
	Path string `json:"path"`
	// Mode is git's: 100644 a file, 100755 an executable, 120000 a link,
	// 040000 a directory, 160000 a submodule.
	Mode string `json:"mode"`
	// Type is blob, tree or commit.
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int64  `json:"size,omitempty"`
}

// Git modes a tree entry carries.
const (
	modeLink      = "120000"
	modeSubmodule = "160000"
)

const (
	opRead         = "read"
	encodingBase64 = "base64"
)

// ErrTreeTruncated reports a tree GitHub did not list in full.
var ErrTreeTruncated = errors.New("github: the repository's tree is too large to list in full")

// MaxTreeBlobBytes is the largest blob a tree reader reads.
const MaxTreeBlobBytes = 1 << 20

// TreeFS returns owner/repo at the full commit sha as a read-only fs.FS. It
// reads the tree once, here; a file's bytes are read when the file is first
// read, at most MaxTreeBlobBytes, and kept.
func TreeFS(ctx context.Context, api TreeAPI, ref Ref, sha string) (fs.FS, error) {
	if address.ValidWorkspace(ref.Owner) != nil || !validRepository(ref.Repo) {
		return nil, fmt.Errorf("github: a tree needs a valid repository")
	}
	if !validSHA(sha) {
		return nil, fmt.Errorf("github: a tree is read at a full commit SHA")
	}
	tree, err := api.Tree(ctx, Ref{Owner: ref.Owner, Repo: ref.Repo}, sha)
	if err != nil {
		return nil, err
	}
	if tree.Truncated {
		return nil, ErrTreeTruncated
	}
	t := &treeFS{
		ctx:   ctx,
		api:   api,
		ref:   Ref{Owner: ref.Owner, Repo: ref.Repo},
		nodes: map[string]*treeNode{".": {name: ".", dir: true}},
		blobs: map[string][]byte{},
	}
	for _, e := range tree.Entries {
		t.add(e)
	}
	for _, n := range t.nodes {
		sort.Slice(n.children, func(i, j int) bool { return n.children[i].name < n.children[j].name })
	}
	return t, nil
}

type treeFS struct {
	ctx   context.Context
	api   TreeAPI
	ref   Ref
	nodes map[string]*treeNode

	mu    sync.Mutex
	blobs map[string][]byte
}

type treeNode struct {
	name     string
	dir      bool
	link     bool
	exec     bool
	sha      string
	size     int64
	children []*treeNode
}

// add places one entry, and every directory on its way. A path fs.FS cannot
// name, a submodule, or a path that is already there is left out.
func (t *treeFS) add(e TreeEntry) {
	if !fs.ValidPath(e.Path) || e.Path == "." || e.Mode == modeSubmodule || e.Type == "commit" {
		return
	}
	if _, ok := t.nodes[e.Path]; ok {
		return
	}
	n := &treeNode{name: path.Base(e.Path), sha: e.SHA, size: e.Size}
	switch {
	case e.Type == "tree":
		n.dir = true
	case e.Mode == modeLink:
		n.link = true
	case e.Type == "blob":
		n.exec = e.Mode == "100755"
	default:
		return
	}
	parent := t.dir(path.Dir(e.Path))
	if parent == nil {
		return
	}
	t.nodes[e.Path] = n
	parent.children = append(parent.children, n)
}

// dir returns the directory at p, made with its parents when the tree lists
// a file before its directory. A file in the way returns nil.
func (t *treeFS) dir(p string) *treeNode {
	if n, ok := t.nodes[p]; ok {
		if !n.dir {
			return nil
		}
		return n
	}
	parent := t.dir(path.Dir(p))
	if parent == nil {
		return nil
	}
	n := &treeNode{name: path.Base(p), dir: true}
	t.nodes[p] = n
	parent.children = append(parent.children, n)
	return n
}

func (t *treeFS) lookup(op, name string) (*treeNode, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	n, ok := t.nodes[name]
	if !ok {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	return n, nil
}

// Open implements fs.FS. A link opens as itself: reading it is an error,
// since its target is never resolved.
func (t *treeFS) Open(name string) (fs.File, error) {
	n, err := t.lookup("open", name)
	if err != nil {
		return nil, err
	}
	if n.link {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("a symbolic link is not followed")}
	}
	return &treeFile{fs: t, path: name, node: n}, nil
}

// Stat implements fs.StatFS from the tree alone, without reading a blob. It
// does not follow a link.
func (t *treeFS) Stat(name string) (fs.FileInfo, error) {
	n, err := t.lookup("stat", name)
	if err != nil {
		return nil, err
	}
	return treeInfo{n}, nil
}

// ReadDir implements fs.ReadDirFS, in name order.
func (t *treeFS) ReadDir(name string) ([]fs.DirEntry, error) {
	n, err := t.lookup("readdir", name)
	if err != nil {
		return nil, err
	}
	if !n.dir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
	}
	out := make([]fs.DirEntry, len(n.children))
	for i, c := range n.children {
		out[i] = fs.FileInfoToDirEntry(treeInfo{c})
	}
	return out, nil
}

// blob reads a file's bytes once.
func (t *treeFS) blob(n *treeNode) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if b, ok := t.blobs[n.sha]; ok {
		return b, nil
	}
	if n.size > MaxTreeBlobBytes {
		return nil, fmt.Errorf("github: blob of %d bytes is over %d", n.size, MaxTreeBlobBytes)
	}
	b, err := t.api.Blob(t.ctx, t.ref, n.sha, MaxTreeBlobBytes)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != n.size {
		return nil, fmt.Errorf("github: blob %s holds %d bytes, its tree says %d", n.sha, len(b), n.size)
	}
	t.blobs[n.sha] = b
	return b, nil
}

type treeInfo struct{ n *treeNode }

func (i treeInfo) Name() string { return i.n.name }
func (i treeInfo) Size() int64 {
	if i.n.dir {
		return 0
	}
	return i.n.size
}
func (i treeInfo) Mode() fs.FileMode {
	switch {
	case i.n.dir:
		return fs.ModeDir | 0o555
	case i.n.link:
		return fs.ModeSymlink | 0o444
	case i.n.exec:
		return 0o555
	}
	return 0o444
}
func (treeInfo) ModTime() time.Time { return time.Time{} }
func (i treeInfo) IsDir() bool      { return i.n.dir }
func (treeInfo) Sys() any           { return nil }

type treeFile struct {
	fs     *treeFS
	path   string
	node   *treeNode
	reader *bytes.Reader
	dirAt  int
}

func (f *treeFile) Stat() (fs.FileInfo, error) { return treeInfo{f.node}, nil }

func (f *treeFile) Read(p []byte) (int, error) {
	if f.node.dir {
		return 0, &fs.PathError{Op: opRead, Path: f.path, Err: errors.New("is a directory")}
	}
	if f.reader == nil {
		b, err := f.fs.blob(f.node)
		if err != nil {
			return 0, &fs.PathError{Op: opRead, Path: f.path, Err: err}
		}
		f.reader = bytes.NewReader(b)
	}
	return f.reader.Read(p)
}

// ReadDir implements fs.ReadDirFile.
func (f *treeFile) ReadDir(count int) ([]fs.DirEntry, error) {
	if !f.node.dir {
		return nil, &fs.PathError{Op: "readdir", Path: f.path, Err: errors.New("not a directory")}
	}
	rest := f.node.children[f.dirAt:]
	if count > 0 && len(rest) > count {
		rest = rest[:count]
	}
	out := make([]fs.DirEntry, len(rest))
	for i, c := range rest {
		out[i] = fs.FileInfoToDirEntry(treeInfo{c})
	}
	f.dirAt += len(rest)
	if count > 0 && len(out) == 0 {
		return nil, io.EOF
	}
	return out, nil
}

func (f *treeFile) Close() error { return nil }

var (
	_ fs.StatFS    = (*treeFS)(nil)
	_ fs.ReadDirFS = (*treeFS)(nil)
)

// Tree reads the recursive tree of the commit sha.
func (a *HTTPAPI) Tree(ctx context.Context, ref Ref, sha string) (Tree, error) {
	if address.ValidWorkspace(ref.Owner) != nil || !validRepository(ref.Repo) {
		return Tree{}, fmt.Errorf("github: a tree needs a valid repository")
	}
	if !validSHA(sha) {
		return Tree{}, fmt.Errorf("github: a tree is read at a full commit SHA")
	}
	var out Tree
	p := fmt.Sprintf("/repos/%s/%s/git/trees/%s?recursive=1", ref.Owner, ref.Repo, sha)
	if err := a.client.Do(ctx, http.MethodGet, p, nil, &out); err != nil {
		return Tree{}, fmt.Errorf("github: read tree: %w", err)
	}
	return out, nil
}

// Blob reads one blob by its id.
func (a *HTTPAPI) Blob(ctx context.Context, ref Ref, sha string, limit int64) ([]byte, error) {
	if address.ValidWorkspace(ref.Owner) != nil || !validRepository(ref.Repo) {
		return nil, fmt.Errorf("github: a blob needs a valid repository")
	}
	if !validSHA(sha) {
		return nil, fmt.Errorf("github: a blob is read by its full id")
	}
	var out struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Size     int64  `json:"size"`
	}
	p := fmt.Sprintf("/repos/%s/%s/git/blobs/%s", ref.Owner, ref.Repo, sha)
	if err := a.client.Do(ctx, http.MethodGet, p, nil, &out); err != nil {
		return nil, fmt.Errorf("github: read blob: %w", err)
	}
	if out.Size > limit {
		return nil, fmt.Errorf("github: blob of %d bytes is over %d", out.Size, limit)
	}
	if out.Encoding != encodingBase64 {
		return nil, fmt.Errorf("github: blob encoded as %q", out.Encoding)
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(out.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("github: blob is not base64: %w", err)
	}
	if int64(len(b)) > limit || int64(len(b)) != out.Size {
		return nil, fmt.Errorf("github: blob holds %d bytes, GitHub says %d", len(b), out.Size)
	}
	return b, nil
}

var (
	_ TreeAPI = (*HTTPAPI)(nil)
	_ TreeAPI = (*Fake)(nil)
)
