package github_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/connectors/github"
)

const (
	checkoutSHA   = "0123456789abcdef0123456789abcdef01234567"
	checkoutToken = "ghs_secret_scoped_token"
)

// entry is one tar entry of a test archive.
type entry struct {
	name     string
	body     string
	typeflag byte
	link     string
	mode     int64
}

// archive is a GitHub-shaped tar.gz: a global header naming the commit,
// then entries under one top directory.
func archive(t *testing.T, commit string, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if commit != "" {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}); err != nil {
			t.Fatal(err)
		}
	}
	short := commit
	if short == "" {
		short = checkoutSHA
	}
	for _, e := range entries {
		// "top/" stands for GitHub's top directory, named for the
		// repository and the commit's short SHA.
		name := e.name
		if rest, ok := strings.CutPrefix(name, "top/"); ok {
			name = "acme-web-" + short[:7] + "/" + rest
		}
		h := &tar.Header{Name: name, Typeflag: e.typeflag, Linkname: e.link, Mode: e.mode}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// githubServer serves the API's tarball redirect and the signed download.
type githubServer struct {
	*httptest.Server
	mu         sync.Mutex
	tarball    []byte
	location   string // overrides the redirect target when set
	apiAuth    []string
	dlAuth     []string
	defaultRef string
	commits    map[string]string
	// compare is the status of default...sha by sha; absent is 404.
	compare map[string]string
}

func newGitHubServer(t *testing.T, tarball []byte) *githubServer {
	s := &githubServer{tarball: tarball, defaultRef: "main", commits: map[string]string{"main": checkoutSHA, checkoutSHA: checkoutSHA}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.URL.Path == "/repos/acme/web":
			s.apiAuth = append(s.apiAuth, r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"default_branch":"`+s.defaultRef+`"}`)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/web/commits/"):
			s.apiAuth = append(s.apiAuth, r.Header.Get("Authorization"))
			if r.Header.Get("Accept") != "application/vnd.github.sha" {
				http.Error(w, "want the sha media type", http.StatusBadRequest)
				return
			}
			sha, ok := s.commits[strings.TrimPrefix(r.URL.EscapedPath(), "/repos/acme/web/commits/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, sha)
		case r.URL.Path == "/repos/acme/web/tarball/"+checkoutSHA:
			s.apiAuth = append(s.apiAuth, r.Header.Get("Authorization"))
			loc := s.location
			if loc == "" {
				loc = "/_codeload/acme/web/tar.gz/" + checkoutSHA + "?token=signed"
			}
			http.Redirect(w, r, loc, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/_codeload/"):
			s.dlAuth = append(s.dlAuth, r.Header.Get("Authorization"))
			_, _ = w.Write(s.tarball)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/web/compare/"):
			base, head, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/acme/web/compare/"), "...")
			status, ok := s.compare[head]
			if !ok || base != s.defaultRef {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"status":"`+status+`","files":[]}`)
		case r.URL.Path == "/repos/private/secret/tarball/"+checkoutSHA:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func checkoutInto(t *testing.T, s *githubServer, lim github.CheckoutLimits) (github.Checkout, string, error) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	c, err := api.Checkout(context.Background(), "acme", "web", checkoutSHA, root, lim)
	return c, dir, err
}

func TestCheckoutWritesTheCommitsFiles(t *testing.T) {
	s := newGitHubServer(t, archive(t, checkoutSHA,
		entry{name: "acme-web-0123456/", typeflag: tar.TypeDir},
		entry{name: "acme-web-0123456/README.md", body: "# web\n"},
		entry{name: "acme-web-0123456/src/", typeflag: tar.TypeDir},
		entry{name: "acme-web-0123456/src/main.go", body: "package main\n"},
		entry{name: "acme-web-0123456/bin/run", body: "#!/bin/sh\n", mode: 0o755},
	))
	c, dir, err := checkoutInto(t, s, github.CheckoutLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Commit != checkoutSHA || c.Repository != "acme/web" || c.Files != 3 || c.Bytes != int64(len("# web\npackage main\n#!/bin/sh\n")) || len(c.Skipped) != 0 {
		t.Fatalf("checkout = %+v", c)
	}
	got, err := os.ReadFile(filepath.Join(dir, "src", "main.go"))
	if err != nil || string(got) != "package main\n" {
		t.Fatalf("src/main.go = %q, %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "bin", "run")); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("bin/run lost its executable bit: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a checkout left a .git directory: %v", err)
	}
}

// The token goes to the API host only: the signed download link is fetched
// with no Authorization, and nothing the checkout writes holds the token.
func TestCheckoutKeepsTheTokenWithTheAPI(t *testing.T) {
	s := newGitHubServer(t, archive(t, checkoutSHA, entry{name: "top/a.txt", body: "a"}))
	_, dir, err := checkoutInto(t, s, github.CheckoutLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.apiAuth) != 1 || s.apiAuth[0] != "Bearer "+checkoutToken {
		t.Fatalf("API saw Authorization %q", s.apiAuth)
	}
	if len(s.dlAuth) != 1 || s.dlAuth[0] != "" {
		t.Fatalf("the download was sent Authorization %q", s.dlAuth)
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(p)
		if bytes.Contains(b, []byte(checkoutToken)) || strings.Contains(p, checkoutToken) {
			t.Errorf("%s holds the token", p)
		}
		return nil
	})
}

func TestCheckoutSkipsLinksAndPathsOutsideTheTree(t *testing.T) {
	outside := t.TempDir()
	s := newGitHubServer(t, archive(t, checkoutSHA,
		entry{name: "top/ok.txt", body: "ok"},
		entry{name: "top/escape", typeflag: tar.TypeSymlink, link: outside},
		entry{name: "top/hard", typeflag: tar.TypeLink, link: "top/ok.txt"},
		entry{name: "top/../../evil.txt", body: "evil"},
		entry{name: "top/dev", typeflag: tar.TypeFifo},
		entry{name: "top/escape/through.txt", body: "through the link"},
	))
	c, dir, err := checkoutInto(t, s, github.CheckoutLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if c.Files != 2 {
		// ok.txt, and escape/through.txt as a plain directory and file,
		// since the link was never made.
		t.Fatalf("files = %d, skipped %+v", c.Files, c.Skipped)
	}
	reasons := map[string]string{}
	for _, sk := range c.Skipped {
		reasons[sk.Path] = sk.Reason
	}
	for _, p := range []string{"escape", "hard", "../../evil.txt", "dev"} {
		if reasons[p] == "" {
			t.Errorf("%s was not listed as skipped: %+v", p, c.Skipped)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("the checkout wrote outside its directory: %v", entries)
	}
	if info, err := os.Lstat(filepath.Join(dir, "escape")); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("escape is a link: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a path that leaves the tree was written")
	}
}

func TestCheckoutBounds(t *testing.T) {
	many := []entry{}
	for _, n := range []string{"a", "b", "c"} {
		many = append(many, entry{name: "top/" + n, body: "xxxx"})
	}
	t.Run("files", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, checkoutSHA, many...))
		if _, _, err := checkoutInto(t, s, github.CheckoutLimits{Files: 2}); !errors.Is(err, github.ErrCheckoutTooLarge) {
			t.Fatalf("err = %v, want too large", err)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, checkoutSHA, many...))
		if _, _, err := checkoutInto(t, s, github.CheckoutLimits{Bytes: 10}); !errors.Is(err, github.ErrCheckoutTooLarge) {
			t.Fatalf("err = %v, want too large", err)
		}
	})
	t.Run("archive", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, checkoutSHA, many...))
		if _, _, err := checkoutInto(t, s, github.CheckoutLimits{ArchiveBytes: 16}); !errors.Is(err, github.ErrCheckoutTooLarge) {
			t.Fatalf("err = %v, want too large", err)
		}
	})
	t.Run("one file is skipped", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, checkoutSHA, entry{name: "top/big", body: strings.Repeat("x", 100)}, entry{name: "top/small", body: "x"}))
		c, _, err := checkoutInto(t, s, github.CheckoutLimits{FileBytes: 10})
		if err != nil || c.Files != 1 || len(c.Skipped) != 1 || c.Skipped[0].Path != "big" {
			t.Fatalf("checkout = %+v, %v", c, err)
		}
	})
	t.Run("depth", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, checkoutSHA, entry{name: "top/a/b/c/d.txt", body: "x"}))
		c, _, err := checkoutInto(t, s, github.CheckoutLimits{Depth: 2})
		if err != nil || c.Files != 0 || len(c.Skipped) != 1 {
			t.Fatalf("checkout = %+v, %v", c, err)
		}
	})
}

func TestCheckoutRefusesAnotherCommitsOrAMixedArchive(t *testing.T) {
	t.Run("commit", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, strings.Repeat("f", 40), entry{name: "top/a", body: "a"}))
		if _, _, err := checkoutInto(t, s, github.CheckoutLimits{}); !errors.Is(err, github.ErrCheckoutArchive) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("two tops", func(t *testing.T) {
		s := newGitHubServer(t, archive(t, checkoutSHA, entry{name: "top/a", body: "a"}, entry{name: "other/b", body: "b"}))
		if _, _, err := checkoutInto(t, s, github.CheckoutLimits{}); !errors.Is(err, github.ErrCheckoutArchive) {
			t.Fatalf("err = %v", err)
		}
	})
}

// A redirect away from GitHub's archive host is refused, and the signed
// link is never in the error.
func TestCheckoutRefusesAForeignDownloadLink(t *testing.T) {
	s := newGitHubServer(t, archive(t, checkoutSHA, entry{name: "top/a", body: "a"}))
	s.location = "https://evil.example/steal?token=signed-secret"
	_, _, err := checkoutInto(t, s, github.CheckoutLimits{})
	if err == nil || strings.Contains(err.Error(), "signed-secret") || strings.Contains(err.Error(), "evil.example") {
		t.Fatalf("err = %v", err)
	}
	if len(s.dlAuth) != 0 {
		t.Fatal("the foreign link was fetched")
	}
}

func TestCheckoutOfARepositoryTheTokenCannotReadFails(t *testing.T) {
	s := newGitHubServer(t, nil)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	if _, err := api.Checkout(context.Background(), "private", "secret", checkoutSHA, root, github.CheckoutLimits{}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveCommit(t *testing.T) {
	s := newGitHubServer(t, nil)
	s.commits["release%2F1.0"] = strings.Repeat("a", 40)
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	ctx := context.Background()
	if sha, err := api.ResolveCommit(ctx, "acme", "web", ""); err != nil || sha != checkoutSHA {
		t.Fatalf("default branch = %q, %v", sha, err)
	}
	if sha, err := api.ResolveCommit(ctx, "acme", "web", "release/1.0"); err != nil || sha != strings.Repeat("a", 40) {
		t.Fatalf("release/1.0 = %q, %v", sha, err)
	}
	if _, err := api.ResolveCommit(ctx, "acme", "web", "missing"); err == nil {
		t.Fatal("a missing ref resolved")
	}
	for _, bad := range []string{"../x", "-x", "a..b", "a b", "refs//x", "x.lock", strings.Repeat("a", 201)} {
		if _, err := api.ResolveCommit(ctx, "acme", "web", bad); !errors.Is(err, github.ErrCheckoutRef) {
			t.Errorf("%q: err = %v, want refused", bad, err)
		}
	}
	s.defaultRef = "../evil"
	if _, err := api.ResolveCommit(ctx, "acme", "web", ""); err == nil {
		t.Fatal("an unusable default branch resolved")
	}
}

// checkoutErr checks out the archive with limits and returns the error.
func checkoutErr(t *testing.T, tarball []byte, lim github.CheckoutLimits) (github.Checkout, error) {
	t.Helper()
	c, _, err := checkoutInto(t, newGitHubServer(t, tarball), lim)
	return c, err
}

// Every entry counts against a bound, directories and skipped ones too, so
// an archive of empty directories or links cannot run on unbounded.
func TestCheckoutBoundsEveryEntry(t *testing.T) {
	var many []entry
	for i := range 60 {
		many = append(many, entry{name: fmt.Sprintf("top/d%d/", i), typeflag: tar.TypeDir})
		many = append(many, entry{name: fmt.Sprintf("top/l%d", i), typeflag: tar.TypeSymlink, link: "x"})
	}
	if _, err := checkoutErr(t, archive(t, checkoutSHA, many...), github.CheckoutLimits{Files: 10}); !errors.Is(err, github.ErrCheckoutTooLarge) {
		t.Fatalf("err = %v, want too large", err)
	}
	if _, err := checkoutErr(t, archive(t, checkoutSHA, many...), github.CheckoutLimits{Entries: 50}); !errors.Is(err, github.ErrCheckoutTooLarge) {
		t.Fatalf("err = %v, want too large", err)
	}
}

// The archive must say which commit it is before anything else, and its top
// directory must end in that commit's short SHA.
func TestCheckoutNeedsTheCommitBeforeAnyEntry(t *testing.T) {
	t.Run("no header", func(t *testing.T) {
		if _, err := checkoutErr(t, archive(t, "", entry{name: "top/a", body: "a"}), github.CheckoutLimits{}); !errors.Is(err, github.ErrCheckoutArchive) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("header late", func(t *testing.T) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "acme-web-0123456/a", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
		_, _ = io.WriteString(tw, "a")
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": checkoutSHA}})
		_ = tw.Close()
		_ = gz.Close()
		if _, err := checkoutErr(t, buf.Bytes(), github.CheckoutLimits{}); !errors.Is(err, github.ErrCheckoutArchive) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("top of another commit", func(t *testing.T) {
		if _, err := checkoutErr(t, archive(t, checkoutSHA, entry{name: "acme-web-fffffff/a", body: "a"}), github.CheckoutLimits{}); !errors.Is(err, github.ErrCheckoutArchive) {
			t.Fatalf("err = %v", err)
		}
	})
}

// A .git directory, in any case and at any depth, is never written: git
// would read its config and hooks.
func TestCheckoutSkipsGitDirectories(t *testing.T) {
	c, err := checkoutErr(t, archive(t, checkoutSHA,
		entry{name: "top/.git/config", body: "[core]"},
		entry{name: "top/sub/.GIT/hooks/post-checkout", body: "#!/bin/sh"},
		entry{name: "top/ok.txt", body: "ok"},
	), github.CheckoutLimits{})
	if err != nil || c.Files != 1 || len(c.Skipped) != 2 {
		t.Fatalf("checkout = %+v, %v", c, err)
	}
}

// What the archive inflates to is bounded, skipped files included, so a
// small archive of large skipped files stops early.
func TestCheckoutBoundsTheInflatedArchive(t *testing.T) {
	var big []entry
	for i := range 8 {
		big = append(big, entry{name: fmt.Sprintf("top/big%d", i), body: strings.Repeat("x", 64<<10)})
	}
	_, err := checkoutErr(t, archive(t, checkoutSHA, big...), github.CheckoutLimits{FileBytes: 1, InflatedBytes: 128 << 10})
	if !errors.Is(err, github.ErrCheckoutTooLarge) {
		t.Fatalf("err = %v, want too large", err)
	}
}

// A context marked for reads of a run's own repository still follows the
// archive's own download link: it is GitHub's archive host, not another
// repository.
func TestCheckoutOnAMarkedContext(t *testing.T) {
	s := newGitHubServer(t, archive(t, checkoutSHA, entry{name: "top/a.txt", body: "a"}))
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	if _, err := api.Checkout(github.ReadWhereNamed(context.Background()), "acme", "web", checkoutSHA, root, github.CheckoutLimits{}); err != nil {
		t.Fatal(err)
	}
}

// A commit named by its SHA must be on the default branch's history: a SHA
// can name a commit pushed only to a fork, which GitHub serves through the
// parent repository too.
func TestResolveCommitOfASHARequiresTheDefaultBranchsHistory(t *testing.T) {
	s := newGitHubServer(t, nil)
	fork := strings.Repeat("b", 40)
	s.commits[fork] = fork
	s.commits["0123456"] = checkoutSHA
	s.compare = map[string]string{checkoutSHA: "behind", fork: "diverged"}
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	ctx := context.Background()
	if sha, err := api.ResolveCommit(ctx, "acme", "web", checkoutSHA); err != nil || sha != checkoutSHA {
		t.Fatalf("a commit on the default branch = %q, %v", sha, err)
	}
	if sha, err := api.ResolveCommit(ctx, "acme", "web", "0123456"); err != nil || sha != checkoutSHA {
		t.Fatalf("an abbreviated commit on the default branch = %q, %v", sha, err)
	}
	if _, err := api.ResolveCommit(ctx, "acme", "web", fork); !errors.Is(err, github.ErrCheckoutRef) {
		t.Fatalf("a fork's commit: err = %v, want refused", err)
	}
	// A branch is the repository's own: no history check.
	if sha, err := api.ResolveCommit(ctx, "acme", "web", "main"); err != nil || sha != checkoutSHA {
		t.Fatalf("main = %q, %v", sha, err)
	}
}

func TestCheckoutOfARepositoryOrCommitGitHubDoesNotFindIsNotFound(t *testing.T) {
	s := newGitHubServer(t, nil)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	if _, err := api.Checkout(context.Background(), "private", "secret", checkoutSHA, root, github.CheckoutLimits{}); !errors.Is(err, github.ErrCheckoutNotFound) {
		t.Fatalf("err = %v, want not found", err)
	}
	if _, err := api.ResolveCommit(context.Background(), "acme", "web", "missing"); !errors.Is(err, github.ErrCheckoutNotFound) {
		t.Fatalf("err = %v, want not found", err)
	}
}

// Directories a file's path makes count against Entries, as directories
// in the archive do, so deep paths cannot make many directories for one
// entry.
func TestCheckoutCountsTheDirectoriesAPathMakes(t *testing.T) {
	tarball := archive(t, checkoutSHA, entry{name: "top/a/b/c/d/e/f.txt", body: "x"})
	if _, err := checkoutErr(t, tarball, github.CheckoutLimits{Entries: 3}); !errors.Is(err, github.ErrCheckoutTooLarge) {
		t.Fatalf("err = %v, want too large", err)
	}
	if c, err := checkoutErr(t, tarball, github.CheckoutLimits{Entries: 6}); err != nil || c.Files != 1 {
		t.Fatalf("within the bound = %+v, %v", c, err)
	}
}

// A ref of fewer than 7 hex characters is refused: GitHub resolves it as
// an abbreviated commit, too short to check against the default branch.
func TestResolveCommitRefusesAShortHexRef(t *testing.T) {
	s := newGitHubServer(t, nil)
	s.commits["abc12"] = checkoutSHA
	api := github.NewHTTPAPIAt(s.URL, checkoutToken, s.Client())
	for _, ref := range []string{"abc12", "0123", "deadbe"} {
		if _, err := api.ResolveCommit(context.Background(), "acme", "web", ref); !errors.Is(err, github.ErrCheckoutRef) {
			t.Errorf("%s: err = %v, want refused", ref, err)
		}
	}
	if _, err := api.ResolveCommit(context.Background(), "acme", "web", "main"); err != nil {
		t.Fatalf("main: %v", err)
	}
}
