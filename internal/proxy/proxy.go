// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

// Package proxy implements the oauthproxy service: an OAuth 2.0 token
// endpoint that answers repeated token requests from a cache, and calls
// the downstream provider only when it has no answer that is still good.
//
// A request is identified by a keyed hash of everything the provider would
// see: the path, the query, the client credentials and the posted form.
// Requests that hash alike share one cached response and, when the cache
// has none, one downstream call. The credentials themselves are held only
// while a request is being answered.
package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// HealthPath answers GET requests with 200 while the service runs.
	HealthPath = "/healthz"

	// maxResponseBody caps the downstream response the proxy will relay.
	maxResponseBody = 1 << 20

	// sweepInterval is how often expired entries are removed.
	sweepInterval = time.Minute

	// expiryMargin is the most that is taken off the life of a token, so
	// that the cache never hands out one that is about to expire. Short
	// lived tokens give up a tenth of their life instead, and never less
	// than a second.
	expiryMargin = 30 * time.Second

	// writeTimeout bounds the writing of one response to a client.
	writeTimeout = 30 * time.Second

	// maxFlights caps the downstream calls that are waiting or in
	// progress, so that a flood of distinct requests cannot queue without
	// limit behind a slow provider.
	maxFlights = 256

	expiresInField = "expires_in"

	// maxLoggedPath is the most of a request path written to the log.
	maxLoggedPath = 256
)

var (
	errClosed           = errors.New("proxy is shutting down")
	errBusy             = errors.New("too many token requests in progress")
	errResponseTooLarge = errors.New("downstream response is too large")
)

// relayedHeaders are the downstream response headers passed to the client.
// Everything else describes the connection to the provider, not the token.
func relayedHeaders() []string {
	return []string{"Content-Type", "Content-Language", "Www-Authenticate", "Retry-After", "Location"}
}

// response is a downstream response, as relayed to clients.
type response struct {
	status int
	header http.Header
	body   []byte

	// fetched is when the request for the response was sent. The life
	// of a token is counted from then and not from when the response
	// arrived, since the provider started counting before it answered.
	fetched time.Time
}

// entry is a cached response and when it stops being served.
type entry struct {
	resp   *response
	expiry time.Time

	// life is how long the token lasts from when it was fetched, and
	// start and end mark the expires_in value in the body. They are set
	// only for a token response that says when it expires.
	life       time.Duration
	start, end int
}

// aged returns the response as it should be served at now. A token
// response has its expires_in replaced by the time the token has left, so
// that a client working out the expiry from it gets the right answer. The
// rest of the body is the provider's, byte for byte.
func (e entry) aged(now time.Time) *response {
	if e.end == 0 {
		return e.resp
	}

	age := max(now.Sub(e.resp.fetched), 0)
	left := strconv.FormatInt(max(int64((e.life-age)/time.Second), 1), 10)

	body := e.resp.body
	if body[e.start] == '"' { // a provider that sends the number as a string
		left = `"` + left + `"`
	}

	aged := *e.resp
	aged.body = slices.Concat(body[:e.start], []byte(left), body[e.end:])

	return &aged
}

// flight is a downstream call in progress. Its result is read only after
// done is closed.
type flight struct {
	done chan struct{}
	resp *response
	err  error
}

// Proxy is the token cache and the http.Handler in front of it. Create one
// with New and release it with Close.
type Proxy struct {
	endpoint       *url.URL
	grantTypes     []string
	ttl            time.Duration
	requestTimeout time.Duration
	maxEntries     int
	maxFlights     int
	log            *slog.Logger
	client         *http.Client
	hashKey        [sha256.Size]byte

	// slots limits the number of downstream calls in progress.
	slots chan struct{}

	// ctx ends when the proxy is closed, which abandons downstream calls.
	ctx    context.Context //nolint:containedctx // the lifetime of the service, not of one call
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	closed  bool
	cache   map[cacheKey]entry
	flights map[cacheKey]*flight
}

// New returns a running Proxy for the settings, which must be valid.
func New(settings Settings) (*Proxy, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}

	endpoint, err := parseEndpoint(settings.Endpoint)
	if err != nil {
		return nil, err
	}

	logger := settings.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	transport := settings.Transport
	if transport == nil {
		transport = newTransport(settings.RequestTimeout)
	}

	ctx, cancel := context.WithCancel(context.Background())

	p := &Proxy{
		endpoint:       endpoint,
		grantTypes:     settings.GrantTypes,
		ttl:            settings.CacheTTL,
		requestTimeout: settings.RequestTimeout,
		maxEntries:     settings.MaxEntries,
		maxFlights:     maxFlights,
		log:            logger,
		client: &http.Client{
			Transport: transport,
			// A redirect is relayed to the client and never followed:
			// following one would post the credentials to wherever it
			// points.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		slots:   make(chan struct{}, settings.PoolSize),
		ctx:     ctx,
		cancel:  cancel,
		cache:   make(map[cacheKey]entry),
		flights: make(map[cacheKey]*flight),
	}

	// rand.Read never fails: it aborts the process if the system cannot
	// supply random bytes.
	_, _ = rand.Read(p.hashKey[:])

	if endpoint.Scheme != "https" && !isLoopback(endpoint.Hostname()) {
		logger.Warn("downstream endpoint is plain HTTP: credentials will cross the network unencrypted",
			"host", endpoint.Host)
	}

	p.wg.Go(p.sweeper)

	return p, nil
}

// newTransport returns the transport used for downstream requests.
func newTransport(timeout time.Duration) *http.Transport {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}

	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

// Close abandons the downstream calls in progress, stops the background
// work and waits for it to finish. Requests received afterwards are
// answered with 503. Close may be called more than once.
func (p *Proxy) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()

	p.cancel()
	p.wg.Wait()
}

// ServeHTTP routes a request: the health check, a token request, or 404.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == HealthPath:
		p.serveHealth(w, r)
	case isTokenPath(r.URL.Path):
		p.serveToken(w, r)
	default:
		writeError(w, http.StatusNotFound, errNotFound, "not found")
	}
}

func (p *Proxy) serveHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, errInvalidRequest, "method not allowed")

		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (p *Proxy) serveToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, errInvalidRequest, "token requests must use POST")

		return
	}

	tr, refused := p.parseTokenRequest(w, r)
	if refused != nil {
		p.log.WarnContext(r.Context(), "token request refused", "path", loggable(r.URL.Path), "reason", refused.description)
		writeError(w, refused.status, refused.code, refused.description)

		return
	}

	resp, cached, err := p.token(r.Context(), tr)
	if err != nil {
		p.replyFailure(w, r, err)

		return
	}

	p.log.InfoContext(r.Context(), "token request answered",
		"path", loggable(tr.path), "status", resp.status, "cached", cached)

	p.reply(w, resp, cached)
}

// token returns the response for tr, from the cache when it holds one and
// otherwise from the downstream provider. Requests for the same key that
// arrive while a downstream call is in progress wait for that call.
func (p *Proxy) token(ctx context.Context, tr *tokenRequest) (resp *response, cached bool, err error) {
	key := p.key(tr)

	p.mu.Lock()

	if p.closed {
		p.mu.Unlock()

		return nil, false, errClosed
	}

	if e, ok := p.cache[key]; ok && time.Now().Before(e.expiry) {
		p.mu.Unlock()

		return e.aged(time.Now()), true, nil
	}

	f, ok := p.flights[key]
	if !ok {
		if len(p.flights) >= p.maxFlights {
			p.mu.Unlock()

			return nil, false, errBusy
		}

		f = &flight{done: make(chan struct{})}
		p.flights[key] = f
		// The call runs on its own goroutine and under the proxy's
		// context, so that it serves every waiter and outlives the
		// client that happened to start it.
		p.wg.Go(func() { p.fly(key, tr, f) }) //nolint:contextcheck // deliberately not the client's context
	}

	p.mu.Unlock()

	select {
	case <-f.done:
		return f.resp, false, f.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

// fly makes the downstream call for a flight, caches a result worth
// keeping and releases everyone waiting on it.
func (p *Proxy) fly(key cacheKey, tr *tokenRequest, f *flight) {
	f.resp, f.err = p.fetch(tr)

	p.mu.Lock()
	delete(p.flights, key)
	if f.err == nil {
		p.store(key, f.resp)
	}
	p.mu.Unlock()

	close(f.done)
}

// fetch sends tr downstream once a slot is free. It waits for a slot no
// longer than it would wait for the provider.
func (p *Proxy) fetch(tr *tokenRequest) (*response, error) {
	queue := time.NewTimer(p.requestTimeout)
	defer queue.Stop()

	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-queue.C:
		return nil, errBusy
	case <-p.ctx.Done():
		return nil, errClosed
	}

	ctx, cancel := context.WithTimeout(p.ctx, p.requestTimeout)
	defer cancel()

	req, err := p.newDownstreamRequest(ctx, tr)
	if err != nil {
		return nil, err
	}

	p.log.InfoContext(ctx, "requesting token downstream", "path", loggable(req.URL.Path))

	// Round strips the monotonic clock reading, so that the age of a
	// response is measured on the wall clock. The monotonic clock stops
	// while a machine sleeps, and a token does not stop expiring.
	sent := time.Now().Round(0)

	// The host is the configured endpoint. Only the path and query come
	// from the client, and they were checked when the request was parsed.
	res, err := p.client.Do(req)
	if err != nil {
		if p.ctx.Err() != nil {
			return nil, errClosed
		}

		return nil, err
	}
	defer res.Body.Close() //nolint:errcheck // nothing useful can be done with a failed close of a body already read

	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponseBody {
		return nil, errResponseTooLarge
	}

	header := make(http.Header)
	for _, name := range relayedHeaders() {
		if values := res.Header.Values(name); len(values) > 0 {
			header[name] = values
		}
	}

	return &response{status: res.StatusCode, header: header, body: body, fetched: sent}, nil
}

// store caches resp under key if it is a response worth keeping. The
// caller holds p.mu.
func (p *Proxy) store(key cacheKey, resp *response) {
	e, ok := p.newEntry(resp)
	if !ok {
		return
	}

	// A slow provider can use up the life of a token before it arrives.
	now := time.Now()
	if !now.Before(e.expiry) {
		return
	}

	if _, replacing := p.cache[key]; !replacing && len(p.cache) >= p.maxEntries {
		p.evict(now)
	}

	p.cache[key] = e
}

// newEntry returns the cache entry for resp, and false if it should not be
// cached. Successes are cached, and so are refusals: sending bad
// credentials again would only get the same answer and count against the
// rate limit. Server errors and rate-limit replies are not, so that the
// next request tries again, and nor is a redirect.
//
// A token that says when it expires is kept until shortly before then. One
// that does not say is kept for the cache TTL. One that says something
// that cannot be a life, such as zero, is not kept at all: it may be of no
// use already, and the next request should get a new one.
func (p *Proxy) newEntry(resp *response) (entry, bool) {
	success := resp.status >= 200 && resp.status <= 299
	refusal := resp.status >= 400 && resp.status <= 499 && resp.status != http.StatusTooManyRequests

	if !success && !refusal {
		return entry{}, false
	}

	e := entry{resp: resp, expiry: resp.fetched.Add(p.ttl)}

	if resp.status != http.StatusOK {
		return e, true
	}

	start, end, ok := expiresInSpan(resp.body)
	if !ok {
		return e, true
	}

	value := resp.body[start:end]
	if string(value) == "null" {
		return e, true // the same as not saying
	}

	life, ok := parseLifetime(value)
	if !ok {
		return entry{}, false
	}

	e.life, e.start, e.end = life, start, end
	// The margin is never less than a second, so that a token served from
	// the cache always has a whole second left to report.
	margin := max(min(expiryMargin, life/10), time.Second)
	e.expiry = resp.fetched.Add(min(p.ttl, life-margin))

	return e, true
}

// tokenLifetime reads expires_in from a token response.
func tokenLifetime(body []byte) (time.Duration, bool) {
	start, end, ok := expiresInSpan(body)
	if !ok {
		return 0, false
	}

	return parseLifetime(body[start:end])
}

// expiresInSpan finds the value of expires_in in a token response: the
// bytes body[start:end]. If the name appears more than once the last one
// counts, as it does to a JSON decoder.
func expiresInSpan(body []byte) (start, end int, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(body))

	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, 0, false
	}

	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return 0, 0, false
		}

		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return 0, 0, false
		}

		if name == expiresInField {
			end = int(dec.InputOffset())
			start, ok = end-len(value), true
		}
	}

	return start, end, ok
}

// parseLifetime reads the value of expires_in. Providers send it as a
// number of seconds, and a few send that number as a string.
func parseLifetime(value []byte) (time.Duration, bool) {
	text := string(value)
	if unquoted, err := strconv.Unquote(text); err == nil {
		text = unquoted
	}

	// ParseFloat accepts "NaN", which is neither above nor below zero.
	seconds, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(seconds) || seconds <= 0 {
		return 0, false
	}

	// Anything longer than this is capped by the cache TTL in any case,
	// and stopping here keeps the conversion below from overflowing.
	const longest = 365 * 24 * time.Hour
	if seconds >= longest.Seconds() {
		return longest, true
	}

	// A fraction of a nanosecond rounds down to no lifetime at all.
	life := time.Duration(seconds * float64(time.Second))
	if life <= 0 {
		return 0, false
	}

	return life, true
}

// evict makes room for one entry: it drops what has expired and, if that
// frees nothing, the entry that would have expired first. The caller
// holds p.mu.
func (p *Proxy) evict(now time.Time) {
	var (
		oldest    cacheKey
		oldestSet bool
		expiry    time.Time
		removed   int
	)

	for key, e := range p.cache {
		if !now.Before(e.expiry) {
			delete(p.cache, key)
			removed++

			continue
		}

		if !oldestSet || e.expiry.Before(expiry) {
			oldest, expiry, oldestSet = key, e.expiry, true
		}
	}

	if removed == 0 && oldestSet {
		delete(p.cache, oldest)
	}
}

// sweeper removes expired entries until the proxy is closed.
func (p *Proxy) sweeper() {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-p.ctx.Done():
			return
		case now := <-ticker.C:
			p.sweep(now)
		}
	}
}

func (p *Proxy) sweep(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for key, e := range p.cache {
		if !now.Before(e.expiry) {
			delete(p.cache, key)
		}
	}
}

// reply relays a downstream response to the client.
func (p *Proxy) reply(w http.ResponseWriter, resp *response, cached bool) {
	header := w.Header()
	maps.Copy(header, resp.header)

	if header.Get("Content-Type") == "" {
		header.Set("Content-Type", jsonContentType)
	}
	if cached {
		age := max(time.Since(resp.fetched), 0)
		header.Set("Age", strconv.FormatInt(int64(age/time.Second), 10))
	}
	setNoStore(header)

	write(w, resp.status, resp.body)
}

// replyFailure answers a request that got no downstream response.
func (p *Proxy) replyFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil:
		// The client has almost certainly gone. The reply is written all
		// the same, so that a request is never answered with an empty 200.
		p.log.InfoContext(r.Context(), "request cancelled before the token arrived", "path", loggable(r.URL.Path))
		writeError(w, http.StatusServiceUnavailable, errTemporarilyUnavailable, "request was cancelled")
	case errors.Is(err, errClosed):
		writeError(w, http.StatusServiceUnavailable, errTemporarilyUnavailable, "proxy is shutting down")
	case errors.Is(err, errBusy):
		p.log.WarnContext(r.Context(), "too many token requests in progress", "path", loggable(r.URL.Path))
		writeError(w, http.StatusServiceUnavailable, errTemporarilyUnavailable, "too many token requests in progress")
	case errors.Is(err, context.DeadlineExceeded):
		p.log.ErrorContext(r.Context(), "downstream request timed out", "path", loggable(r.URL.Path))
		writeError(w, http.StatusGatewayTimeout, errTemporarilyUnavailable, "downstream provider did not answer in time")
	default:
		p.log.ErrorContext(r.Context(), "downstream request failed", "path", loggable(r.URL.Path), "error", scrub(err))
		writeError(w, http.StatusBadGateway, errServerError, "downstream provider could not be reached")
	}
}

// loggable returns a request path in a form fit for the log: without line
// breaks, which a client could use to forge a log entry, and cut to a
// length that one request cannot fill the log with.
func loggable(path string) string {
	path = strings.ReplaceAll(path, "\n", "")
	path = strings.ReplaceAll(path, "\r", "")

	if len(path) <= maxLoggedPath {
		return path
	}

	end := maxLoggedPath
	for end > 0 && !utf8.RuneStart(path[end]) {
		end-- // do not cut a character in half
	}

	return path[:end] + "..."
}

// scrub returns err without the URLs that the HTTP client adds to it. A
// URL carries the query of the request, which can hold a secret.
func scrub(err error) error {
	for {
		urlErr, ok := errors.AsType[*url.Error](err)
		if !ok {
			return err
		}

		err = urlErr.Err
	}
}
