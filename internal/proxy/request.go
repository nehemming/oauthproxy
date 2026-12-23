// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

const (
	// tokenSuffix is how the path of every token request ends.
	tokenSuffix = "/token"

	// maxRequestBody caps the form a client may post.
	maxRequestBody = 1 << 20

	formContentType = "application/x-www-form-urlencoded"
)

// cacheKey identifies a token request without holding its credentials.
type cacheKey [sha256.Size]byte

// tokenRequest is a token request received from a client, held only for as
// long as it takes to answer it.
type tokenRequest struct {
	// path is the request path, which ends with tokenSuffix.
	path string

	// query is the raw query string, passed downstream unchanged.
	query string

	// authorization is the Basic Authorization header, or blank when the
	// client credentials are in the form.
	authorization string

	// form is the posted form, encoded with its keys in sorted order.
	form string
}

// refusal is the reply to a request the proxy will not pass downstream.
type refusal struct {
	status      int
	code        string
	description string
}

// isTokenPath reports whether p is a path the proxy forwards. A path that
// is not absolute, or not in its shortest form, is refused: appended to the
// base path of the downstream endpoint, it could name something outside it.
func isTokenPath(p string) bool {
	return strings.HasPrefix(p, "/") && strings.HasSuffix(p, tokenSuffix) && path.Clean(p) == p
}

// parseTokenRequest reads a token request from r. It returns either the
// request or the reason it is refused.
func (p *Proxy) parseTokenRequest(w http.ResponseWriter, r *http.Request) (*tokenRequest, *refusal) {
	// RawPath is set when the path was escaped in a way that decoding and
	// encoding it again would change, such as a slash sent as %2F. The
	// downstream path is built from the decoded form, so such a request
	// would reach a different path from the one it named. It is refused.
	if r.URL.RawPath != "" {
		return nil, &refusal{
			http.StatusBadRequest, errInvalidRequest,
			"request path has an escaped character that cannot be passed on unchanged",
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)

	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return nil, &refusal{http.StatusRequestEntityTooLarge, errInvalidRequest, "request body is too large"}
		}

		return nil, &refusal{http.StatusBadRequest, errInvalidRequest, "request body is not a valid form"}
	}

	grants := r.PostForm["grant_type"]
	if len(grants) != 1 {
		return nil, &refusal{
			http.StatusBadRequest, errInvalidRequest,
			"request must be a form post with exactly one grant_type",
		}
	}
	if !slices.Contains(p.grantTypes, grants[0]) {
		return nil, &refusal{http.StatusBadRequest, errUnsupportedGrantType, "grant type is not supported by this proxy"}
	}

	// A fragment is never sent to a server, so one that arrives glued to
	// the query is not part of the request.
	query, _, _ := strings.Cut(r.URL.RawQuery, "#")

	tr := &tokenRequest{
		path:  r.URL.Path,
		query: query,
		form:  r.PostForm.Encode(),
	}

	if _, err := url.Parse(p.downstreamURL(tr).String()); err != nil {
		return nil, &refusal{http.StatusBadRequest, errInvalidRequest, "request path or query is not valid"}
	}

	// Client credentials sent in the header are passed on as they came.
	// Any other authorization scheme has no meaning for a token request
	// and is dropped.
	if _, _, ok := r.BasicAuth(); ok {
		tr.authorization = r.Header.Get("Authorization")
	}

	return tr, nil
}

// key returns the cache key for tr: a keyed hash over every part of the
// request that the downstream provider sees. The hash key is random and
// lives only as long as the process, so a cache key cannot be tested
// against guessed credentials outside it.
func (p *Proxy) key(tr *tokenRequest) cacheKey {
	mac := hmac.New(sha256.New, p.hashKey[:])

	for _, field := range []string{tr.path, tr.query, tr.authorization, tr.form} {
		// The length goes first so that no two lists of fields can
		// produce the same bytes.
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(field)))
		mac.Write(size[:])
		mac.Write([]byte(field))
	}

	var key cacheKey
	mac.Sum(key[:0])

	return key
}

// downstreamURL returns the URL tr is sent to: the endpoint with the
// request path appended. The host always comes from the endpoint.
func (p *Proxy) downstreamURL(tr *tokenRequest) *url.URL {
	u := *p.endpoint
	u.Path = strings.TrimSuffix(p.endpoint.Path, "/") + tr.path
	u.RawPath = ""
	u.RawQuery = tr.query

	return &u
}

// newDownstreamRequest builds the request that carries tr to the provider.
func (p *Proxy) newDownstreamRequest(ctx context.Context, tr *tokenRequest) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.downstreamURL(tr).String(), strings.NewReader(tr.form))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", formContentType)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "oauthproxy")
	if tr.authorization != "" {
		req.Header.Set("Authorization", tr.authorization)
	}

	return req, nil
}
