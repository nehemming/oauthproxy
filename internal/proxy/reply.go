// Copyright 2018-2026 Neil Hemming
// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"encoding/json"
	"net/http"
	"time"
)

const jsonContentType = "application/json;charset=UTF-8"

// Error codes used in the proxy's own replies. Where RFC 6749 section 5.2
// defines a code for the condition, that code is used.
const (
	errInvalidRequest         = "invalid_request"
	errUnsupportedGrantType   = "unsupported_grant_type"
	errServerError            = "server_error"
	errTemporarilyUnavailable = "temporarily_unavailable"
	errNotFound               = "not_found"
)

// errorBody is the JSON body of an error reply, in the shape RFC 6749 gives
// token endpoint errors.
type errorBody struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// writeError replies with an error raised by the proxy itself.
func writeError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, errorBody{Error: code, Description: description})
}

// writeJSON replies with v encoded as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		// Only the fixed shapes in this package are ever encoded.
		body = []byte(`{"error":"` + errServerError + `"}`)
		status = http.StatusInternalServerError
	}

	header := w.Header()
	header.Set("Content-Type", jsonContentType)
	setNoStore(header)

	write(w, status, body)
}

// setNoStore marks a reply as not to be stored by any HTTP cache, as
// RFC 6749 section 5.1 requires of token responses.
func setNoStore(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("Pragma", "no-cache")
	header.Set("X-Content-Type-Options", "nosniff")
}

// write sends the status and body, giving a slow client a bounded time to
// take them.
func write(w http.ResponseWriter, status int, body []byte) {
	// Not every ResponseWriter can set a deadline. One that cannot is not
	// a network connection, and has no slow client to guard against.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeTimeout))

	w.WriteHeader(status)
	// A failed write means the client has gone: there is nobody to tell.
	_, _ = w.Write(body)
}
