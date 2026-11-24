package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// APIError represents a non-2xx response from the Optimi Platform API.
// Handlers emit RFC 7807 application/problem+json payloads; authentication and
// tenancy middleware may emit plain-text HTTP errors.
type APIError struct {
	StatusCode int
	Type       string
	Title      string
	Code       string
	Detail     string
	RawBody    string
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Detail)
	if msg == "" {
		msg = strings.TrimSpace(e.Title)
	}
	if msg == "" {
		msg = strings.TrimSpace(e.RawBody)
	}
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	if e.Code != "" {
		return fmt.Sprintf("optimi API error (status %d, code %s): %s", e.StatusCode, e.Code, msg)
	}
	return fmt.Sprintf("optimi API error (status %d): %s", e.StatusCode, msg)
}

// IsNotFound reports whether err is a 404 Not Found API error.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsConflict reports whether err is a 409 Conflict API error.
func IsConflict(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

// IsVersionConflict reports whether err is an optimistic concurrency conflict
// (409 with code "version_conflict" or "stale_invitation").
func IsVersionConflict(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		return false
	}
	return apiErr.Code == "version_conflict" || apiErr.Code == "stale_invitation"
}

// HasCode reports whether err is an APIError with the given Platform problem code.
func HasCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// CheckStatus returns nil for 2xx HTTP status codes and a structured *APIError
// for all non-2xx responses. It parses RFC 7807 application/problem+json bodies
// when present and falls back to plain-text middleware errors.
func CheckStatus(statusCode int, contentType string, body []byte) error {
	if statusCode >= 200 && statusCode < 300 {
		return nil
	}
	return parseAPIError(statusCode, contentType, body)
}

// CheckResponse is a convenience wrapper around CheckStatus for *http.Response
// values returned alongside a pre-read body (such as generated client responses).
func CheckResponse(resp *http.Response, body []byte) error {
	if resp == nil {
		return errors.New("optimi API error: nil HTTP response")
	}
	return CheckStatus(resp.StatusCode, resp.Header.Get("Content-Type"), body)
}

type problemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func parseAPIError(statusCode int, contentType string, body []byte) *APIError {
	raw := strings.TrimSpace(string(body))
	apiErr := &APIError{
		StatusCode: statusCode,
		RawBody:    raw,
	}

	if strings.Contains(strings.ToLower(contentType), "json") && len(body) > 0 {
		var problem problemBody
		if err := json.Unmarshal(body, &problem); err == nil {
			apiErr.Type = problem.Type
			apiErr.Title = problem.Title
			apiErr.Code = problem.Code
			apiErr.Detail = problem.Detail
			if apiErr.Detail != "" || apiErr.Code != "" || apiErr.Title != "" {
				return apiErr
			}
		}
	}

	apiErr.Detail = raw
	return apiErr
}
