package github

import (
	"context"
	"crypto/sha1" //nolint:gosec // git names a blob by its SHA-1; this is an id, not a check
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strings"
)

// FakeTree is what SeedTree installs: a commit's files and links.
type FakeTree struct {
	// Files maps a path to its content.
	Files map[string]string
	// Links maps a path to the target its link names.
	Links map[string]string
	// Truncated makes the tree read report that GitHub cut it short.
	Truncated bool
}

// FakeTreeReads counts the reads a tree reader made of the fake.
type FakeTreeReads struct {
	Trees int
	Blobs int
}

type fakeTrees struct {
	trees map[string]Tree
	blobs map[string][]byte
	reads FakeTreeReads
}

// SeedTree installs the tree of owner/repo at the commit sha.
func (f *Fake) SeedTree(ref Ref, sha string, tree FakeTree) error {
	if !validSHA(sha) {
		return fmt.Errorf("github: seed a tree at a full commit SHA")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.treeData.trees == nil {
		f.treeData.trees = map[string]Tree{}
		f.treeData.blobs = map[string][]byte{}
	}
	out := Tree{SHA: sha, Truncated: tree.Truncated}
	dirs := map[string]bool{}
	addDirs := func(p string) {
		for d := path.Dir(p); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	put := func(p, mode, content string) {
		id := gitBlobID(content)
		f.treeData.blobs[id] = []byte(content)
		out.Entries = append(out.Entries, TreeEntry{Path: p, Mode: mode, Type: "blob", SHA: id, Size: int64(len(content))})
		addDirs(p)
	}
	for p, c := range tree.Files {
		put(p, "100644", c)
	}
	for p, target := range tree.Links {
		put(p, modeLink, target)
	}
	for d := range dirs {
		out.Entries = append(out.Entries, TreeEntry{Path: d, Mode: "040000", Type: "tree", SHA: gitBlobID("tree " + d)})
	}
	sort.Slice(out.Entries, func(i, j int) bool { return out.Entries[i].Path < out.Entries[j].Path })
	f.treeData.trees[strings.ToLower(ref.Owner+"/"+ref.Repo)+":"+sha] = out
	return nil
}

// TreeReads returns the tree and blob reads made so far.
func (f *Fake) TreeReads() FakeTreeReads {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.treeData.reads
}

// Tree implements TreeAPI.
func (f *Fake) Tree(_ context.Context, ref Ref, sha string) (Tree, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return Tree{}, f.Err
	}
	f.treeData.reads.Trees++
	t, ok := f.treeData.trees[strings.ToLower(ref.Owner+"/"+ref.Repo)+":"+sha]
	if !ok {
		return Tree{}, fmt.Errorf("github: read tree: not found")
	}
	t.Entries = append([]TreeEntry(nil), t.Entries...)
	return t, nil
}

// Blob implements TreeAPI.
func (f *Fake) Blob(_ context.Context, _ Ref, sha string, limit int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return nil, f.Err
	}
	f.treeData.reads.Blobs++
	b, ok := f.treeData.blobs[sha]
	if !ok {
		return nil, fmt.Errorf("github: read blob: not found")
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("github: blob of %d bytes is over %d", len(b), limit)
	}
	return append([]byte(nil), b...), nil
}

func gitBlobID(content string) string {
	h := sha1.New() //nolint:gosec // git's object id
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write([]byte(content))
	return hex.EncodeToString(h.Sum(nil))
}
