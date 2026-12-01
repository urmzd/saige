package github

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

// A checkout is one commit of a repository written as plain files into a
// directory the host chose. It reads the repository's archive at a full
// commit SHA through the REST API, so it needs no git binary, leaves no
// .git directory, remote or credential behind, and never runs anything
// from the repository. The archive's own download link is followed without
// the token: GitHub signs it for one short-lived download.
//
// What it writes is bounded and plain: regular files and directories only,
// every path inside the directory, links and special files skipped and
// listed. A checkout over a bound fails as a whole, so a caller never mistakes
// a partial tree for the commit.

// CheckoutAPI reads one commit of one repository as files.
type CheckoutAPI interface {
	// ResolveCommit returns the full commit SHA ref names in owner/repo.
	// An empty ref is the repository's default branch.
	ResolveCommit(ctx context.Context, owner, repo, ref string) (string, error)
	// Checkout writes owner/repo at the full commit sha into dst, which
	// must be empty, within limits.
	Checkout(ctx context.Context, owner, repo, sha string, dst *os.Root, limits CheckoutLimits) (Checkout, error)
}

var _ CheckoutAPI = (*HTTPAPI)(nil)

// Default bounds on one checkout. A host may set others in CheckoutLimits.
const (
	// DefaultCheckoutArchiveBytes is the most of the compressed archive read.
	DefaultCheckoutArchiveBytes = 256 << 20
	// DefaultCheckoutBytes is the most all written files hold together.
	DefaultCheckoutBytes = 512 << 20
	// DefaultCheckoutFiles is the most files written.
	DefaultCheckoutFiles = 50_000
	// DefaultCheckoutFileBytes is the largest file written; a larger one is
	// skipped and listed.
	DefaultCheckoutFileBytes = 16 << 20
	// DefaultCheckoutDepth is the deepest a path may be, in directories.
	DefaultCheckoutDepth = 64
	// DefaultCheckoutTimeout bounds the download and the writing together.
	DefaultCheckoutTimeout = 5 * time.Minute
	// MaxCheckoutSkipped is the most skipped paths a Checkout lists; past
	// it, SkippedMore counts them.
	MaxCheckoutSkipped = 64
	// MaxCheckoutRef is the longest ref ResolveCommit takes.
	MaxCheckoutRef = 200
)

// CheckoutLimits bound one checkout. A zero field takes its default.
type CheckoutLimits struct {
	ArchiveBytes int64
	Bytes        int64
	Files        int
	FileBytes    int64
	Depth        int
	Timeout      time.Duration
}

func (l CheckoutLimits) withDefaults() CheckoutLimits {
	if l.ArchiveBytes <= 0 {
		l.ArchiveBytes = DefaultCheckoutArchiveBytes
	}
	if l.Bytes <= 0 {
		l.Bytes = DefaultCheckoutBytes
	}
	if l.Files <= 0 {
		l.Files = DefaultCheckoutFiles
	}
	if l.FileBytes <= 0 {
		l.FileBytes = DefaultCheckoutFileBytes
	}
	if l.Depth <= 0 {
		l.Depth = DefaultCheckoutDepth
	}
	if l.Timeout <= 0 {
		l.Timeout = DefaultCheckoutTimeout
	}
	return l
}

// Checkout is what a checkout wrote.
type Checkout struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Files      int    `json:"files"`
	Bytes      int64  `json:"bytes"`
	// Skipped are paths in the archive that were not written, with why.
	Skipped     []CheckoutSkip `json:"skipped,omitempty"`
	SkippedMore int            `json:"skipped_more,omitempty"`
}

// CheckoutSkip is one path a checkout did not write.
type CheckoutSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

var (
	// ErrCheckoutTooLarge reports a checkout over one of its bounds.
	ErrCheckoutTooLarge = errors.New("github: checkout is over its bounds")
	// ErrCheckoutRef reports a ref ResolveCommit does not take.
	ErrCheckoutRef = errors.New("github: not a usable ref")
	// ErrCheckoutArchive reports an archive that is not one commit's tree.
	ErrCheckoutArchive = errors.New("github: the archive is not the commit's tree")
)

// ValidCheckoutRef reports whether ref is a branch, tag or commit name
// ResolveCommit takes: at most MaxCheckoutRef characters of letters,
// digits and ._/-, with no empty, dot or dot-dot segment and no leading
// dash.
func ValidCheckoutRef(ref string) bool {
	if ref == "" || len(ref) > MaxCheckoutRef || strings.HasPrefix(ref, "-") {
		return false
	}
	for _, r := range ref {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '/' || r == '-' {
			continue
		}
		return false
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".lock") {
			return false
		}
	}
	return !strings.Contains(ref, "..")
}

// ResolveCommit implements CheckoutAPI. It follows no redirect: a renamed or
// moved repository is an error, never another repository's commit.
func (a *HTTPAPI) ResolveCommit(ctx context.Context, owner, repo, ref string) (string, error) {
	if err := validRepositoryName(owner, repo); err != nil {
		return "", err
	}
	if ref == "" {
		var meta struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := a.getJSON(ctx, fmt.Sprintf("/repos/%s/%s", owner, repo), &meta); err != nil {
			return "", fmt.Errorf("github: read %s/%s: %w", owner, repo, err)
		}
		if !ValidCheckoutRef(meta.DefaultBranch) {
			return "", fmt.Errorf("github: %s/%s names no usable default branch", owner, repo)
		}
		ref = meta.DefaultBranch
	}
	if !ValidCheckoutRef(ref) {
		return "", fmt.Errorf("%w: %q", ErrCheckoutRef, ref)
	}
	resp, err := a.get(ctx, fmt.Sprintf("/repos/%s/%s/commits/%s", owner, repo, url.PathEscape(ref)), "application/vnd.github.sha", true)
	if err != nil {
		return "", fmt.Errorf("github: resolve %s in %s/%s: %w", ref, owner, repo, err)
	}
	defer drain(resp)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", fmt.Errorf("github: resolve %s in %s/%s: %w", ref, owner, repo, err)
	}
	sha := strings.ToLower(strings.TrimSpace(string(raw)))
	if !validSHA(sha) {
		return "", fmt.Errorf("github: resolve %s in %s/%s: the answer is not a commit SHA", ref, owner, repo)
	}
	return sha, nil
}

// Checkout implements CheckoutAPI.
func (a *HTTPAPI) Checkout(ctx context.Context, owner, repo, sha string, dst *os.Root, limits CheckoutLimits) (Checkout, error) {
	if err := validRepositoryName(owner, repo); err != nil {
		return Checkout{}, err
	}
	if !validSHA(sha) {
		return Checkout{}, fmt.Errorf("github: a checkout needs a full commit SHA")
	}
	if dst == nil {
		return Checkout{}, fmt.Errorf("github: a checkout needs a directory")
	}
	sha = strings.ToLower(sha)
	limits = limits.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()

	resp, err := a.get(ctx, fmt.Sprintf("/repos/%s/%s/tarball/%s", owner, repo, sha), "application/vnd.github+json", false)
	if err != nil {
		return Checkout{}, fmt.Errorf("github: archive of %s/%s: %w", owner, repo, err)
	}
	if isRedirect(resp.StatusCode) {
		loc, lerr := resp.Request.URL.Parse(resp.Header.Get("Location"))
		drain(resp)
		if lerr != nil || !a.archiveHost(loc) {
			// The link is signed: it is never put in an error or a log.
			return Checkout{}, fmt.Errorf("github: archive of %s/%s: the download link is not GitHub's", owner, repo)
		}
		resp, err = a.download(ctx, loc)
		if err != nil {
			return Checkout{}, fmt.Errorf("github: archive of %s/%s: %w", owner, repo, err)
		}
	}
	defer drain(resp)
	out := Checkout{Repository: owner + "/" + repo, Commit: sha}
	if err := extract(resp.Body, dst, sha, limits, &out); err != nil {
		if ctx.Err() != nil {
			return Checkout{}, fmt.Errorf("github: archive of %s/%s: %w", owner, repo, ctx.Err())
		}
		return Checkout{}, fmt.Errorf("github: archive of %s/%s: %w", owner, repo, err)
	}
	return out, nil
}

// archiveHost reports whether loc is where GitHub serves an archive for
// the API at a.client.Base: codeload.github.com for github.com, and for
// GitHub Enterprise Server its own host or its codeload subdomain. It is
// on the API's scheme, with no credentials in it.
func (a *HTTPAPI) archiveHost(loc *url.URL) bool {
	base, err := url.Parse(a.client.Base)
	if err != nil || loc == nil || loc.User != nil || loc.Scheme != base.Scheme {
		return false
	}
	host := strings.ToLower(loc.Host)
	if strings.EqualFold(base.Host, "api.github.com") {
		return host == "codeload.github.com"
	}
	return host == strings.ToLower(base.Host) || host == "codeload."+strings.ToLower(base.Host)
}

// get sends one GET to the API with its headers and accept, following no
// redirect. ok200 makes any other status an error; otherwise a redirect is
// returned to the caller to follow.
func (a *HTTPAPI) get(ctx context.Context, p, accept string, ok200 bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.client.Base+p, nil)
	if err != nil {
		return nil, err
	}
	for k, vs := range a.client.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", accept)
	resp, err := a.noRedirects().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK || !ok200 && isRedirect(resp.StatusCode) {
		return resp, nil
	}
	drain(resp)
	return nil, fmt.Errorf("status %d", resp.StatusCode)
}

func (a *HTTPAPI) getJSON(ctx context.Context, p string, out any) error {
	return a.client.Do(ctx, http.MethodGet, p, nil, out)
}

// download fetches the archive at its signed link with no header of the
// API's: the token stays with the API host.
func (a *HTTPAPI) download(ctx context.Context, loc *url.URL) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc.String(), nil)
	if err != nil {
		return nil, errors.New("the download link is not usable")
	}
	resp, err := a.noRedirects().Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			// url.Error names the signed link; keep only what went wrong.
			err = uerr.Err
		}
		return nil, fmt.Errorf("download: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		drain(resp)
		return nil, fmt.Errorf("download: status %d", resp.StatusCode)
	}
	return resp, nil
}

// noRedirects is the API's client with no redirect followed and no overall
// timeout: the caller's context bounds a download that may take minutes.
func (a *HTTPAPI) noRedirects() *http.Client {
	c := &http.Client{Timeout: 0}
	if a.client.HTTP != nil {
		c.Transport, c.Jar = a.client.HTTP.Transport, a.client.HTTP.Jar
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func drain(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

// capped fails a read past n bytes, so an archive over its bound is an
// error and not a quiet truncation.
type capped struct {
	r io.Reader
	n int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.n < 0 {
		return 0, fmt.Errorf("%w: the archive is larger than its bound", ErrCheckoutTooLarge)
	}
	if int64(len(p)) > c.n+1 {
		p = p[:c.n+1]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	if c.n < 0 {
		return n, fmt.Errorf("%w: the archive is larger than its bound", ErrCheckoutTooLarge)
	}
	return n, err
}

// extract writes the tar.gz archive r into dst. GitHub's archive holds one
// top directory named for the repository and commit, and a global header
// whose comment is the commit; a different commit, or more than one top
// directory, is not this commit's tree.
func extract(r io.Reader, dst *os.Root, sha string, lim CheckoutLimits, out *Checkout) error {
	gz, err := gzip.NewReader(&capped{r: r, n: lim.ArchiveBytes})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCheckoutArchive, err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	skip := func(p, reason string) {
		if len(out.Skipped) >= MaxCheckoutSkipped {
			out.SkippedMore++
			return
		}
		out.Skipped = append(out.Skipped, CheckoutSkip{Path: p, Reason: reason})
	}
	top := ""
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, ErrCheckoutTooLarge) {
				return err
			}
			return fmt.Errorf("%w: %v", ErrCheckoutArchive, err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			if c := strings.TrimSpace(h.PAXRecords["comment"]); c != "" && !strings.EqualFold(c, sha) {
				return fmt.Errorf("%w: it is of commit %s", ErrCheckoutArchive, c)
			}
			continue
		}
		first, rest, _ := strings.Cut(h.Name, "/")
		if top == "" {
			top = first
		}
		if first != top || first == "" {
			return fmt.Errorf("%w: it holds more than one top directory", ErrCheckoutArchive)
		}
		rest = strings.TrimSuffix(rest, "/")
		if rest == "" {
			continue
		}
		display := clip(rest)
		if !fs.ValidPath(rest) || strings.ContainsAny(rest, "\\\x00") {
			skip(display, "not a usable path")
			continue
		}
		if strings.Count(rest, "/")+1 > lim.Depth {
			skip(display, fmt.Sprintf("deeper than %d directories", lim.Depth))
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := dst.MkdirAll(rest, 0o755); err != nil {
				skip(display, "its directory could not be made")
			}
		case tar.TypeReg:
			if h.Size > lim.FileBytes {
				skip(display, fmt.Sprintf("larger than %d bytes", lim.FileBytes))
				continue
			}
			if out.Files+1 > lim.Files {
				return fmt.Errorf("%w: more than %d files", ErrCheckoutTooLarge, lim.Files)
			}
			if out.Bytes+h.Size > lim.Bytes {
				return fmt.Errorf("%w: more than %d bytes of files", ErrCheckoutTooLarge, lim.Bytes)
			}
			if err := writeEntry(dst, rest, h, tr); err != nil {
				if errors.Is(err, ErrCheckoutTooLarge) || errors.Is(err, ErrCheckoutArchive) {
					return err
				}
				skip(display, "it could not be written")
				continue
			}
			out.Files++
			out.Bytes += h.Size
		case tar.TypeSymlink, tar.TypeLink:
			skip(display, "a link, which a checkout never writes")
		default:
			skip(display, "not a regular file")
		}
	}
	if top == "" {
		return fmt.Errorf("%w: it is empty", ErrCheckoutArchive)
	}
	return nil
}

// writeEntry writes one regular file. It is made new, never written
// through something already there.
func writeEntry(dst *os.Root, name string, h *tar.Header, r io.Reader) error {
	if dir := path.Dir(name); dir != "." {
		if err := dst.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	mode := fs.FileMode(0o644)
	if h.Mode&0o111 != 0 {
		mode = 0o755
	}
	f, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, h.Size))
	cerr := f.Close()
	if err != nil {
		_ = dst.Remove(name)
		if errors.Is(err, ErrCheckoutTooLarge) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrCheckoutArchive, err)
	}
	if n != h.Size {
		_ = dst.Remove(name)
		return fmt.Errorf("%w: a file ends early", ErrCheckoutArchive)
	}
	return cerr
}

// clip bounds a path kept in a skip.
func clip(p string) string {
	const most = 300
	if len(p) <= most {
		return p
	}
	return p[:most]
}
