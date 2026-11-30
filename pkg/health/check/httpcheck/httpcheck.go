// Package httpcheck checks that a web endpoint answers with an expected
// status. One entry judges one condition, http/<name>.
//
// The request can be routed to a fixed address (connect_to) or to an address
// resolved through DNS-over-HTTPS (doh); either way TLS verification, SNI and
// the Host header keep using the URL host. Optional headers take their values
// from environment variables, and an optional container must be healthy too.
//
// Redirects are not followed unless follow_redirects is set: the first
// response is judged.
//
// An answer inside the status range can also be judged by its body: the first
// 64 KiB must match expect_body and must not match forbid_body. The body is
// read only when one of them or a value block is set. It never appears in a
// reading, except the masked value the block extracts: a good reading shows
// that detail instead of the plain status, a Bad one appends it after its
// reasons.
//
// A refused credential is told from a down app: a 401 or 403 answer, or a
// redirect to a host matching auth_redirect (the login page of a gateway in
// front of the app). A redirect that is not followed is judged from its
// Location; a followed one stops before the matching hop is requested. The
// text names the host only, never the path or query. This auth judgement
// precedes the status and the body.
//
// Verdicts: an answer inside the status range (and, when set, with an
// acceptable body) is Good; a status outside it, a body that fails the
// patterns or cannot be read, a transport failure (DNS, refused, timeout, TLS,
// too many redirects), a DoH answer that the name does not exist or has no
// address, an unhealthy container or one that does not exist is Bad. A missing or placeholder
// secret, any other failed DoH resolution, a failed container lookup or a
// cancelled run cannot be judged: the condition is omitted and CheckResult.Err
// says why. With auth_refusal: checker_error a 401 or 403 answer is not judged
// either; it raises the checker error http/<name>/auth.
package httpcheck

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Toshik1978/tgshd/pkg/health"
	"github.com/Toshik1978/tgshd/pkg/health/config"
	"github.com/Toshik1978/tgshd/pkg/health/detail"
)

const (
	// maxRedirects is the number of redirects followed before giving up.
	maxRedirects = 5
	userAgent    = "tgshd-health"
	// maxBody is how much of the answer expect_body and forbid_body see.
	maxBody = 64 << 10
)

// kindAuth is the checker-error kind of a refused credential
// (http/<name>/auth).
const kindAuth = "auth"

// errTooManyRedirects stops a redirect chain longer than maxRedirects.
var errTooManyRedirects = errors.New("more than 5 redirects")

// errAuthRedirect stops a redirect that heads for the login page
// (auth_redirect). It is wrapped in an authRedirectError naming the host.
var errAuthRedirect = errors.New("redirected to the login page")

// authRedirectError carries the host of the login page a redirect pointed at.
type authRedirectError struct{ host string }

func (e *authRedirectError) Error() string { return errAuthRedirect.Error() + " at " + e.host }

func (e *authRedirectError) Unwrap() error { return errAuthRedirect }

// ErrContainerNotFound is returned by a Containers source when the named
// container does not exist. The check judges it down.
var ErrContainerNotFound = errors.New("container does not exist")

// Resolver resolves a host name to its addresses, A records first
// (implemented by *doh.Resolver).
type Resolver interface {
	Lookup(ctx context.Context, host string) ([]netip.Addr, error)
}

// Containers reports whether a container is running and healthy. A container
// that does not exist is reported with an error wrapping ErrContainerNotFound.
type Containers interface {
	ContainerHealthy(ctx context.Context, name string) (bool, error)
}

// Dialer opens network connections (implemented by *net.Dialer).
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Options are the collaborators of a Check.
type Options struct {
	// Dialer opens connections; nil selects a plain net.Dialer.
	Dialer Dialer
	// Resolver resolves the URL host; required when the entry sets doh.
	Resolver Resolver
	// Containers judges the entry's container; required when it sets container.
	Containers Containers
	// LookupEnv reads the header secret; nil selects os.LookupEnv.
	LookupEnv func(key string) (string, bool)
	// TLSConfig is cloned for the requests; nil selects the system roots.
	TLSConfig *tls.Config
	// Masker hides secrets in the value detail; nil masks nothing.
	Masker *detail.Masker
}

// Check is one configured HTTP endpoint check.
type Check struct {
	name       string
	key        string
	url        string
	timeout    time.Duration
	status     [2]int
	headers    []config.Header
	container  string
	containers Containers
	lookupEnv  func(key string) (string, bool)
	client     *http.Client
	// follow follows redirects (follow_redirects); otherwise the first
	// response is judged.
	follow bool
	// expect and forbid judge the first maxBody bytes of the answer; nil when
	// the entry sets no such pattern.
	expect, forbid *regexp.Regexp
	// authCheckerError turns a 401 or 403 into a checker error
	// (auth_refusal: checker_error) instead of a Bad reading.
	authCheckerError bool
	// authRedirect is the host pattern of a login page (auth_redirect); empty
	// when the entry sets none.
	authRedirect string
	// value extracts the detail shown in the reading (value block); nil when
	// the entry sets none.
	value *detail.Spec
}

// outcome is the judgement of one aspect of the condition.
type outcome struct {
	text string
	bad  bool
	// err is set when the aspect could not be judged.
	err error
	// detail is the extracted value text (value block), empty when nothing
	// was extracted. A Bad reading appends it after the reasons.
	detail string
	// ignored marks a value that is not a number under non_numeric: ignore: it
	// judges nothing, and the condition is left untouched unless another
	// aspect is bad.
	ignored bool
	// unreadable marks a value that is not a number under non_numeric:
	// unreadable: text is its reason.
	unreadable bool
}

// New builds the check for one http entry of the configuration.
func New(entry config.HTTP, opts Options) (*Check, error) {
	// The url is never repeated in an error: its userinfo or query may be
	// secret, and the start error is pushed to Telegram and email.
	u, err := url.Parse(entry.URL)
	if err != nil {
		return nil, fmt.Errorf("http/%s: url is not a valid URL", entry.Name)
	}

	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("http/%s: url must be an absolute http or https URL", entry.Name)
	}

	if err := checkOptions(&entry, &opts); err != nil {
		return nil, fmt.Errorf("http/%s: %w", entry.Name, err)
	}

	m, mErr := compileMatchers(entry, opts.Masker)
	if mErr != nil {
		return nil, fmt.Errorf("http/%s: %w", entry.Name, mErr)
	}

	timeout := entry.Timeout.Duration()

	d := &dialer{base: opts.Dialer, host: u.Hostname(), connectTo: entry.ConnectTo, timeout: timeout}
	if entry.DoH != "" {
		d.resolver = opts.Resolver
	}

	if d.base == nil {
		d.base = &net.Dialer{Timeout: timeout}
	}

	if opts.LookupEnv == nil {
		opts.LookupEnv = os.LookupEnv
	}

	c := &Check{
		name:       entry.Name,
		key:        "http/" + entry.Name,
		url:        entry.URL,
		timeout:    timeout,
		status:     entry.Status,
		headers:    entry.Headers,
		container:  entry.Container,
		containers: opts.Containers,
		lookupEnv:  opts.LookupEnv,
		follow:     entry.FollowRedirects,
		expect:     m.expect,
		forbid:     m.forbid,
		value:      m.value,

		authCheckerError: entry.AuthRefusal == config.AuthRefusalCheckerError,
		authRedirect:     entry.AuthRedirect,
	}
	c.client = newClient(d, opts.TLSConfig, c.checkRedirect)

	return c, nil
}

// Key returns the condition key, http/<name>.
func (c *Check) Key() string { return c.key }

// Run judges the endpoint (and its container, when configured) once.
func (c *Check) Run(ctx context.Context) health.CheckResult {
	headers, err := c.headerValues()
	if err != nil {
		return health.CheckResult{Err: err}
	}

	return c.result(c.probe(ctx, headers), c.checkContainer(ctx))
}

// probe sends the request and judges the answer.
//
// The request gets the entry's timeout but ends before the run's deadline
// (see health.Bound), so an endpoint that hangs past what is left of the run
// is judged Bad too and the run is never abandoned with its reading.
func (c *Check) probe(ctx context.Context, headers http.Header) outcome {
	reqCtx, cancel, limit := health.Bound(ctx, c.timeout)
	defer cancel()
	within := withinText(limit, c.timeout)

	trace := &dohTrace{}
	reqCtx = context.WithValue(reqCtx, traceKey{}, trace)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.url, http.NoBody)
	if err != nil {
		return outcome{err: fmt.Errorf("build request: %w", err)}
	}

	req.Header.Set("User-Agent", userAgent)

	maps.Copy(req.Header, headers)

	resp, err := c.client.Do(req)
	if err != nil {
		// A refused credential is a definitive answer, not a transport failure:
		// it must not reach failure (DoH fallback, cancel, DNS).
		if are, ok := errors.AsType[*authRedirectError](err); ok {
			return c.refusedLogin(are.host)
		}

		return failure(ctx, trace, err, within)
	}

	defer func() { _ = resp.Body.Close() }()

	if c.authCheckerError && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		return outcome{err: health.CheckError{
			Kind: kindAuth, Err: fmt.Errorf("endpoint refused the credentials (%d)", resp.StatusCode),
		}}
	}

	if host, ok := c.loginHost(resp); ok {
		return c.refusedLogin(host)
	}

	if lo, hi := c.status[0], c.status[1]; resp.StatusCode < lo || resp.StatusCode > hi {
		return outcome{bad: true, text: fmt.Sprintf("status %d, expected %d-%d", resp.StatusCode, lo, hi)}
	}

	return c.judgeBody(ctx, trace, resp, within)
}

// loginHost reports the host of an unfollowed 3xx answer whose Location points
// at the login page. A missing or unparsable Location is not a refused
// credential; a relative one resolves against the request URL.
func (c *Check) loginHost(resp *http.Response) (string, bool) {
	if c.authRedirect == "" || resp.StatusCode < 300 || resp.StatusCode > 399 {
		return "", false
	}

	loc, err := resp.Location()
	if err != nil || !config.MatchHost(c.authRedirect, loc.Host) {
		return "", false
	}

	return loc.Host, true
}

// refusedLogin is the outcome of a redirect to the login page at host (host
// only, never the path or query): a checker error with auth_refusal:
// checker_error, otherwise Bad.
func (c *Check) refusedLogin(host string) outcome {
	text := "redirected to the login page at " + host
	if c.authCheckerError {
		return outcome{err: health.CheckError{Kind: kindAuth, Err: fmt.Errorf("endpoint %s", text)}}
	}

	return outcome{bad: true, text: text}
}

// judgeBody judges the body of an answer whose status is acceptable. It reads
// nothing unless expect_body, forbid_body or value is set, and the body text
// reaches the outcome only as the masked value detail. With a detail a good
// reading shows it in place of the plain status. A read that fails is
// classified like a failed request (see failure): a run cancelled by the
// caller is not judged.
func (c *Check) judgeBody(ctx context.Context, trace *dohTrace, resp *http.Response, within string) outcome {
	good := outcome{text: fmt.Sprintf("status %d", resp.StatusCode)}

	if c.expect == nil && c.forbid == nil && c.value == nil {
		return good
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return failure(ctx, trace, err, within)
	}

	return c.bodyVerdict(good, body, c.evaluate(body))
}

// matchers are the compiled body judgements of an entry.
type matchers struct {
	expect, forbid *regexp.Regexp
	value          *detail.Spec
}

// compileMatchers compiles expect_body, forbid_body and the value block. The
// errors never name the url.
func compileMatchers(entry config.HTTP, masker *detail.Masker) (matchers, error) {
	var (
		m   matchers
		err error
	)

	if m.expect, m.forbid, err = compileBodyPatterns(entry); err != nil {
		return matchers{}, err
	}

	if entry.Value != nil {
		if m.value, err = detail.New(entry.Value.DetailConfig(), masker); err != nil {
			return matchers{}, fmt.Errorf("value: %w", err)
		}
	}

	return m, nil
}

// compileBodyPatterns compiles expect_body and forbid_body. The config loader
// validates them, so a failure here means a hand-built config. The error names
// the key, never the url.
func compileBodyPatterns(entry config.HTTP) (expect, forbid *regexp.Regexp, err error) {
	if entry.ExpectBody != "" {
		if expect, err = regexp.Compile(entry.ExpectBody); err != nil {
			return nil, nil, fmt.Errorf("expect_body: %w", err)
		}
	}

	if entry.ForbidBody != "" {
		if forbid, err = regexp.Compile(entry.ForbidBody); err != nil {
			return nil, nil, fmt.Errorf("forbid_body: %w", err)
		}
	}

	return expect, forbid, nil
}

// failure classifies a failed request: a definitive negative DoH answer
// (NXDOMAIN or NODATA) means the endpoint is down; any other DoH lookup that
// failed or did not finish, or a run cancelled by the caller, is not a
// judgement; anything else means the endpoint is down.
func failure(ctx context.Context, trace *dohTrace, err error, within string) outcome {
	if dohErr := trace.failed(within); dohErr != nil {
		if text, ok := negativeAnswer(dohErr); ok {
			return outcome{bad: true, text: text}
		}

		return outcome{err: dohErr}
	}

	if ctx.Err() != nil {
		return outcome{err: fmt.Errorf("request not completed: %w", ctx.Err())}
	}

	return outcome{bad: true, text: describe(err, within)}
}

// withinText says how long a request had: its timeout, or, when the run's
// deadline cut it shorter, that deadline.
func withinText(limit, timeout time.Duration) string {
	if limit < timeout {
		return "before the run deadline"
	}

	return "within " + timeout.String()
}

func (c *Check) checkContainer(ctx context.Context) outcome {
	if c.container == "" {
		return outcome{}
	}

	ctx, cancel, _ := health.Bound(ctx, c.timeout)
	defer cancel()

	healthy, err := c.containers.ContainerHealthy(ctx, c.container)

	switch {
	case errors.Is(err, ErrContainerNotFound):
		return outcome{bad: true, text: fmt.Sprintf("container %s does not exist", c.container)}
	case err != nil:
		return outcome{err: fmt.Errorf("container %s: %w", c.container, err)}
	case !healthy:
		return outcome{bad: true, text: fmt.Sprintf("container %s is not healthy", c.container)}
	default:
		return outcome{text: fmt.Sprintf("container %s is healthy", c.container)}
	}
}

// checkRedirect stops at the first response unless redirects are followed.
// When they are, it refuses the hop to the login page (auth_redirect) before
// it is requested, follows at most maxRedirects and keeps the secret headers
// away from any hop whose scheme or host differs from the configured URL
// (net/http only strips Authorization and cookies, and only across domains).
func (c *Check) checkRedirect(req *http.Request, via []*http.Request) error {
	if !c.follow {
		return http.ErrUseLastResponse
	}

	if c.authRedirect != "" && config.MatchHost(c.authRedirect, req.URL.Host) {
		return &authRedirectError{host: req.URL.Host}
	}

	if len(via) > maxRedirects {
		return errTooManyRedirects
	}

	if first := via[0].URL; req.URL.Scheme != first.Scheme || !strings.EqualFold(req.URL.Host, first.Host) {
		for i := range c.headers {
			req.Header.Del(c.headers[i].Name)
		}
	}

	return nil
}

// result merges the aspects into the single condition: any Bad aspect makes
// it Bad (with Err for aspects that could not be judged, a partial failure);
// otherwise a value that is not a number under non_numeric: unreadable makes a
// transient Unknown reading; otherwise an unjudged aspect (or a non-number
// under non_numeric: ignore) omits the condition; otherwise it is Good.
func (c *Check) result(parts ...outcome) health.CheckResult {
	m := merge(parts)
	res := health.CheckResult{Err: errors.Join(m.errs...)}

	switch {
	case len(m.bad) > 0:
		if m.shown != "" {
			m.bad = append(m.bad, m.shown)
		}

		res.Readings = []health.Reading{c.reading(health.Bad, m.bad)}
	case len(m.unread) > 0:
		// Transient: the runner reports it as the checker error
		// http/<name>/unreadable once it has lasted the check's threshold.
		rd := c.reading(health.Unknown, m.unread)
		rd.Transient = true
		res.Readings = []health.Reading{rd}
	case res.Err == nil && !m.ignored:
		res.Readings = []health.Reading{c.reading(health.Good, m.good)}
	}

	return res
}

// merged is the aspects of a condition sorted by what they say.
type merged struct {
	bad, good, unread []string
	errs              []error
	shown             string
	ignored           bool
}

func merge(parts []outcome) merged {
	var m merged

	for _, p := range parts {
		if p.detail != "" {
			m.shown = p.detail
		}

		switch {
		case p.err != nil:
			m.errs = append(m.errs, p.err)
		case p.ignored:
			m.ignored = true
		case p.unreadable:
			m.unread = append(m.unread, p.text)
		case p.bad:
			m.bad = append(m.bad, p.text)
		case p.text != "":
			m.good = append(m.good, p.text)
		}
	}

	return m
}

// reading names the entry first ("http <name>: …"), like the command and
// freshness checks, so an alert says which endpoint it is about.
func (c *Check) reading(v health.Verdict, texts []string) health.Reading {
	text := "http " + c.name + ": " + strings.Join(texts, "; ")

	return health.Reading{Key: c.key, Verdict: v, Kind: health.State, Text: text}
}

// checkOptions verifies that the collaborators the entry needs are present.
func checkOptions(entry *config.HTTP, opts *Options) error {
	if entry.DoH != "" && opts.Resolver == nil {
		return errors.New("doh is set but no resolver was provided")
	}

	if entry.Container != "" && opts.Containers == nil {
		return errors.New("container is set but no container source was provided")
	}

	for i := range entry.Headers {
		if hasControl(entry.Headers[i].Prefix) {
			return errors.New("header prefix contains a control character")
		}
	}

	return nil
}

// newClient returns a client that dials through d, keeps no idle connections
// (every run measures a fresh connection) and vets redirects with redirect.
func newClient(d *dialer, tlsConfig *tls.Config, redirect func(*http.Request, []*http.Request) error) *http.Client {
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tlsConfig = tlsConfig.Clone()
	}

	return &http.Client{
		Transport: &http.Transport{
			DialContext:       d.DialContext,
			TLSClientConfig:   tlsConfig,
			DisableKeepAlives: true,
		},
		CheckRedirect: redirect,
	}
}

// describe turns a transport error into a short text. It never includes the
// URL (which may carry a query secret) nor any header.
func describe(err error, within string) string {
	if errors.Is(err, errTooManyRedirects) {
		return errTooManyRedirects.Error()
	}

	if ne, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || (ok && ne.Timeout()) {
		return "no answer " + within
	}

	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		return fmt.Sprintf("DNS lookup of %s failed: %s", dnsErr.Name, dnsErr.Err)
	}

	if errors.Is(err, syscall.ECONNREFUSED) {
		return "connection refused"
	}

	if certErr, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "TLS: " + certErr.Err.Error()
	}

	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}

	return "request failed: " + err.Error()
}
