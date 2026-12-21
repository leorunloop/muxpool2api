package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const (
	// DefaultRepository is used when neither MUXPOOL2API_UPDATE_REPO nor an explicit
	// Options.Repository supplies a valid owner/name pair.
	DefaultRepository = "leorunloop/muxpool2api"
	// MaxResponseBytes bounds how much of a discovery response is read.
	MaxResponseBytes int64 = 2 << 20
	defaultTimeout         = 10 * time.Second
)

var (
	// ErrInvalidJSON means the releases document was not valid JSON.
	ErrInvalidJSON = errors.New("invalid JSON")
	// ErrUnexpectedDocument means the payload was not a releases array or did
	// not contain the expected release tag.
	ErrUnexpectedDocument = errors.New("unexpected release document")
	// ErrNoReleaseTag means the latest-release redirect lacked a tag.
	ErrNoReleaseTag = errors.New("no release tag in redirect target")
	// ErrResponseTooLarge means the response exceeded the configured cap.
	ErrResponseTooLarge = errors.New("response body too large")
	// ErrChecksumMismatch means the downloaded asset's SHA256 did not match.
	ErrChecksumMismatch = errors.New("SHA256 mismatch")
)

// HTTPStatusError carries only the status code so that error strings never
// include request URLs.
type HTTPStatusError struct{ Code int }

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// networkError deliberately keeps the underlying error out of Error(): it may
// embed the request URL, and last_error is persisted and shown in the panel.
type networkError struct{ err error }

func (e *networkError) Error() string { return "network error" }
func (e *networkError) Unwrap() error { return e.err }

// Release is the subset of a GitHub release the updater needs.
type Release struct {
	TagName     string
	Draft       bool
	Prerelease  bool
	HTMLURL     string
	PublishedAt string
}

// safeURL mirrors Python safe_url: only an https://github.com/ link is kept,
// whitespace is trimmed and overlong URLs are cut to 300 bytes.
func safeURL(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "https://github.com/") {
		return ""
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// PickLatest selects the highest pure stable release. Drafts, prereleases and
// anything that is not vX.Y.Z (build metadata included) are skipped.
func PickLatest(releases []Release) (version, tag, releaseURL, publishedAt string, ok bool) {
	best := ""
	for _, r := range releases {
		if r.Draft || r.Prerelease {
			continue
		}
		t := strings.TrimSpace(r.TagName)
		if len(t) > 64 {
			t = t[:64]
		}
		if !IsStableTag(t) {
			continue
		}
		if best == "" || semver.Compare(t, best) > 0 {
			best = t
			tag = t
			releaseURL = safeURL(r.HTMLURL)
			publishedAt = r.PublishedAt
			if len(publishedAt) > 32 {
				publishedAt = publishedAt[:32]
			}
		}
	}
	if best == "" {
		return "", "", "", "", false
	}
	return strings.TrimPrefix(best, "v"), tag, releaseURL, publishedAt, true
}

func isStringValue(v any) string {
	s, _ := v.(string)
	return s
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	default:
		return true
	}
}

// parseGitHubReleases decodes the Releases API array. A JSON document that is
// not an array is ErrUnexpectedDocument; individual non-object entries are
// skipped, as in Python pick_latest.
func parseGitHubReleases(body []byte) ([]Release, error) {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, ErrInvalidJSON
	}
	arr, ok := doc.([]any)
	if !ok {
		return nil, ErrUnexpectedDocument
	}
	out := make([]Release, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, Release{
			TagName:     isStringValue(m["tag_name"]),
			Draft:       truthy(m["draft"]),
			Prerelease:  truthy(m["prerelease"]),
			HTMLURL:     isStringValue(m["html_url"]),
			PublishedAt: isStringValue(m["published_at"]),
		})
	}
	return out, nil
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// describeFailure maps an internal error to the short, URL-free text stored in
// last_error and shown to the panel.
func describeFailure(err error) string {
	var he *HTTPStatusError
	if errors.As(err, &he) {
		return fmt.Sprintf("HTTP %d", he.Code)
	}
	if errors.Is(err, ErrInvalidJSON) {
		return "invalid JSON"
	}
	if errors.Is(err, ErrUnexpectedDocument) || errors.Is(err, ErrNoReleaseTag) {
		return "unexpected release document"
	}
	if errors.Is(err, ErrResponseTooLarge) {
		return "response body too large"
	}
	var ne *networkError
	if errors.As(err, &ne) {
		if isTimeout(ne.err) || errors.Is(err, context.DeadlineExceeded) {
			return "network error: timeout"
		}
		if errors.Is(ne.err, context.Canceled) {
			return "network error: canceled"
		}
		return "network error"
	}
	if isTimeout(err) {
		return "network error: timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "network error: canceled"
	}
	return "check failed"
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrResponseTooLarge
	}
	return data, nil
}

// newHTTPClient builds the updater's HTTP client. When proxy is non-empty the
// configured update proxy slot is used; otherwise the request is direct (no
// implicit environment proxy), which keeps the configured proxy authoritative.
func newHTTPClient(proxy string) (*http.Client, func()) {
	tr := &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 0,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
	if proxy != "" {
		if u, err := url.Parse(proxy); err == nil && u.Scheme != "" && u.Host != "" {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: tr}, tr.CloseIdleConnections
}

// clientFor returns the injected client when present; otherwise it builds a
// per-check client (optionally through the proxy slot) plus a cleanup func.
func clientFor(injected *http.Client, proxy string) (*http.Client, func()) {
	if injected != nil {
		return injected, func() {}
	}
	return newHTTPClient(proxy)
}

func githubToken() string { return strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) }

// fetchAPIBody performs the GitHub Releases API request. The token is read
// from the environment on every call and is only ever sent in a header.
func fetchAPIBody(ctx context.Context, client *http.Client, apiURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, ErrNoReleaseTag
	}
	req.Header.Set("User-Agent", "muxpool2api-update-check")
	req.Header.Set("Accept", "application/vnd.github+json")
	if tok := githubToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &networkError{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPStatusError{Code: resp.StatusCode}
	}
	body, err := readLimited(resp.Body, MaxResponseBytes)
	if err != nil {
		if errors.Is(err, ErrResponseTooLarge) {
			return nil, ErrResponseTooLarge
		}
		return nil, &networkError{err: err}
	}
	return body, nil
}

var releaseTagPathRE = regexp.MustCompile(`/releases/tag/([^/?#]+)`)

// fetchLatestViaRedirect resolves https://github.com/<repo>/releases/latest
// without following redirects. GitHub answers 302 with a Location pointing at
// /releases/tag/<tag>; the tag is taken from that target.
func fetchLatestViaRedirect(ctx context.Context, client *http.Client, latestURL string) (*Release, error) {
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return nil, ErrNoReleaseTag
	}
	req.Header.Set("User-Agent", "muxpool2api-update-check")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := noRedirect.Do(req)
	if err != nil {
		return nil, &networkError{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return nil, &HTTPStatusError{Code: resp.StatusCode}
	}
	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" {
		return nil, ErrNoReleaseTag
	}
	base := resp.Request.URL
	if base == nil {
		base, _ = url.Parse(latestURL)
	}
	resolved, err := base.Parse(loc)
	if err != nil {
		return nil, ErrNoReleaseTag
	}
	m := releaseTagPathRE.FindStringSubmatch(resolved.String())
	if m == nil {
		return nil, ErrNoReleaseTag
	}
	tag, err := url.PathUnescape(m[1])
	if err != nil || tag == "" {
		return nil, ErrNoReleaseTag
	}
	return &Release{TagName: tag, HTMLURL: resolved.String()}, nil
}

// fetchReleases tries the API first and falls back to the latest-release
// redirect only when the API request itself failed (transport, HTTP status,
// body read). As in Python, a malformed API document does not fall back.
// Each hop gets its own timeout; the original API error is reported when the
// fallback also fails.
func fetchReleases(ctx context.Context, client *http.Client, apiURL, latestURL string, timeout time.Duration) ([]Release, error) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	apiCtx, cancel := context.WithTimeout(ctx, timeout)
	body, apiErr := fetchAPIBody(apiCtx, client, apiURL)
	cancel()
	if apiErr == nil {
		return parseGitHubReleases(body)
	}
	fbCtx, cancelFB := context.WithTimeout(ctx, timeout)
	rel, fbErr := fetchLatestViaRedirect(fbCtx, client, latestURL)
	cancelFB()
	if fbErr != nil {
		return nil, apiErr
	}
	return []Release{*rel}, nil
}
