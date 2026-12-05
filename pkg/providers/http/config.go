// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package http

import (
	"cmp"
	"fmt"
	nethttp "net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mitchellh/mapstructure"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
)

const (
	defaultPageSize         = 100
	defaultMaxPages         = 1000
	defaultTimeout          = 5 * time.Minute
	defaultAttemptTimeout   = 30 * time.Second
	defaultMaxResponseBytes = 32 << 20 // 32 MiB per page

	missingNodesError = "error"
	missingNodesWarn  = "warn"

	paginationNone   = "none"
	paginationPage   = "page"
	paginationOffset = "offset"
	paginationCursor = "cursor"

	completionEmpty = "empty"
	completionShort = "short"

	parsingDefault = "default"
	parsingMapping = "mapping"
)

// Params is the decoded provider.params (providerParams) block. Unknown fields
// are rejected so that misplaced settings and credentials fail at load time.
type Params struct {
	Request          RequestConfig    `mapstructure:"request"`
	Auth             *AuthParams      `mapstructure:"auth"`
	Pagination       PaginationConfig `mapstructure:"pagination"`
	Parsing          ParsingConfig    `mapstructure:"parsing"`
	MissingNodes     string           `mapstructure:"missingNodes"`
	TrimTiers        int              `mapstructure:"trimTiers"`
	Timeout          string           `mapstructure:"timeout"`
	AttemptTimeout   string           `mapstructure:"attemptTimeout"`
	MaxResponseBytes int64            `mapstructure:"maxResponseBytes"`
}

// RequestConfig describes the topology request: the endpoint URL and its static
// headers and query. Only GET is supported, so Method accepts GET or nothing.
type RequestConfig struct {
	URL     string            `mapstructure:"url"`
	Method  string            `mapstructure:"method"`
	Headers map[string]string `mapstructure:"headers"`
	Query   map[string]string `mapstructure:"query"`
}

// PaginationConfig holds request-side pagination settings. Values extracted
// from a response, such as the next cursor, are owned by the parser.
// Validation applies defaults in place before discovery.
type PaginationConfig struct {
	Mode          string `mapstructure:"mode"`
	SizeParam     string `mapstructure:"sizeParam"`
	PageParam     string `mapstructure:"pageParam"`
	InitialPage   *int   `mapstructure:"initialPage"`
	OffsetParam   string `mapstructure:"offsetParam"`
	InitialOffset *int   `mapstructure:"initialOffset"`
	CursorParam   string `mapstructure:"cursorParam"`
	Completion    string `mapstructure:"completion"`
	MaxPages      int    `mapstructure:"maxPages"`
}

// ParsingConfig selects the default parser or JSON Pointer field mappings.
type ParsingConfig struct {
	Type         string        `mapstructure:"type"`
	ItemsPointer *string       `mapstructure:"itemsPointer"`
	Fields       *FieldsConfig `mapstructure:"fields"`
}

// FieldsConfig holds JSON Pointers. NextCursor is evaluated against the whole
// response; the others are evaluated against each item.
type FieldsConfig struct {
	Identity          string `mapstructure:"identity"`
	Region            string `mapstructure:"region"`
	NetworkPath       string `mapstructure:"networkPath"`
	AcceleratorDomain string `mapstructure:"acceleratorDomain"`
	NextCursor        string `mapstructure:"nextCursor"`
}

// config is the validated, ready-to-use provider configuration.
type config struct {
	url *url.URL
	// authHeader names the header set from the authenticator; empty for none.
	authHeader       string
	headers          nethttp.Header
	query            url.Values
	pagination       *PaginationConfig
	parser           *parser
	missingNodes     string
	trimTiers        int
	timeout          time.Duration
	attemptTimeout   time.Duration
	maxResponseBytes int64
}

func badGateway(format string, args ...any) *httperr.Error {
	return httperr.NewError(nethttp.StatusBadGateway, fmt.Sprintf(format, args...))
}

func badRequest(format string, args ...any) *httperr.Error {
	return httperr.NewError(nethttp.StatusBadRequest, fmt.Sprintf(format, args...))
}

func decodeStrict(input, output any) error {
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:      output,
		ErrorUnused: true,
	})
	if err != nil {
		return err
	}
	return decoder.Decode(input)
}

// parseDuration parses an optional positive duration, returning def when unset.
func parseDuration(name, raw string, def time.Duration, example string) (time.Duration, *httperr.Error) {
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, badRequest("'%s' must be a positive duration such as %q", name, example)
	}
	return d, nil
}

// parseConfig validates decoded provider parameters without network I/O.
// authHeader names the header the authenticator sets, which static headers
// must not set.
func parseConfig(params *Params, authHeader string) (*config, *httperr.Error) {
	endpoint, err := parseEndpoint(params.Request.URL)
	if err != nil {
		return nil, err
	}
	cfg := &config{
		url:              endpoint,
		authHeader:       authHeader,
		missingNodes:     missingNodesError,
		maxResponseBytes: defaultMaxResponseBytes,
	}

	if err := cfg.setRequest(&params.Request, authHeader); err != nil {
		return nil, err
	}
	if err := cfg.setPagination(&params.Pagination); err != nil {
		return nil, err
	}
	p, err := newParser(&params.Parsing, cfg.pagination.Mode == paginationCursor)
	if err != nil {
		return nil, err
	}
	cfg.parser = p

	switch params.MissingNodes {
	case "", missingNodesError:
	case missingNodesWarn:
		cfg.missingNodes = missingNodesWarn
	default:
		return nil, badRequest("'missingNodes' must be %q or %q", missingNodesError, missingNodesWarn)
	}

	if params.TrimTiers < 0 {
		return nil, badRequest("'trimTiers' must be nonnegative")
	}
	cfg.trimTiers = params.TrimTiers

	if cfg.timeout, err = parseDuration("timeout", params.Timeout, defaultTimeout, "5m"); err != nil {
		return nil, err
	}
	if cfg.attemptTimeout, err = parseDuration("attemptTimeout", params.AttemptTimeout, defaultAttemptTimeout, "30s"); err != nil {
		return nil, err
	}
	if params.MaxResponseBytes < 0 {
		return nil, badRequest("'maxResponseBytes' must not be negative")
	}
	if params.MaxResponseBytes > 0 {
		cfg.maxResponseBytes = params.MaxResponseBytes
	}

	return cfg, nil
}

// parseEndpoint validates the topology endpoint. Credentials never travel in
// the URL, so user information, a query string, and a fragment are rejected.
func parseEndpoint(raw string) (*url.URL, *httperr.Error) {
	if raw == "" {
		return nil, badRequest("'request.url' is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, badRequest("'request.url' must be an absolute HTTPS URL without user information, query string, or fragment")
	}
	return u, nil
}

func (cfg *config) setRequest(req *RequestConfig, authHeader string) *httperr.Error {
	switch strings.ToUpper(req.Method) {
	case "", nethttp.MethodGet:
	default:
		return badRequest("'request.method' must be GET")
	}

	cfg.headers = make(nethttp.Header)
	for name, value := range req.Headers {
		if !validHeaderName(name) || !validHeaderValue(value) {
			return badRequest("invalid static header %q", name)
		}
		canonical := textproto.CanonicalMIMEHeaderKey(name)
		switch {
		case len(cfg.headers.Values(canonical)) > 0:
			// "X-Tenant" and "x-tenant" are one header; which value won would
			// depend on map iteration order.
			return badRequest("static header %q is set more than once (header names are case-insensitive)", canonical)
		case canonical == "Authorization" || canonical == "Proxy-Authorization":
			return badRequest("static header %q must not carry credentials; configure 'auth' instead", name)
		case authHeader != "" && canonical == textproto.CanonicalMIMEHeaderKey(authHeader):
			return badRequest("static header %q conflicts with the authentication header", name)
		case canonical == "Host" || canonical == "Content-Length":
			return badRequest("static header %q is not allowed", name)
		}
		cfg.headers.Set(canonical, value)
	}
	if cfg.headers.Get("Accept") == "" {
		cfg.headers.Set("Accept", "application/json")
	}

	cfg.query = make(url.Values)
	for name, value := range req.Query {
		if name == "" {
			return badRequest("static query parameter names must not be empty")
		}
		cfg.query.Set(name, value)
	}
	return nil
}

// allowedPagination lists the pagination settings each mode accepts.
var allowedPagination = map[string][]string{
	paginationNone:   {},
	paginationPage:   {"sizeParam", "pageParam", "initialPage", "completion", "maxPages"},
	paginationOffset: {"sizeParam", "offsetParam", "initialOffset", "completion", "maxPages"},
	paginationCursor: {"sizeParam", "cursorParam", "maxPages"},
}

func (cfg *config) setPagination(p *PaginationConfig) *httperr.Error {
	p.Mode = cmp.Or(p.Mode, paginationNone)
	allowed, ok := allowedPagination[p.Mode]
	if !ok {
		return badRequest("'pagination.mode' must be one of none, page, offset, cursor")
	}
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"sizeParam", p.SizeParam != ""}, {"pageParam", p.PageParam != ""}, {"initialPage", p.InitialPage != nil},
		{"offsetParam", p.OffsetParam != ""}, {"initialOffset", p.InitialOffset != nil},
		{"cursorParam", p.CursorParam != ""}, {"completion", p.Completion != ""}, {"maxPages", p.MaxPages != 0},
	} {
		if f.set && !slices.Contains(allowed, f.name) {
			return badRequest("'pagination.%s' is not valid with pagination mode %q", f.name, p.Mode)
		}
	}
	if p.MaxPages < 0 {
		return badRequest("'pagination.maxPages' must not be negative")
	}
	if p.MaxPages == 0 {
		p.MaxPages = defaultMaxPages
	}

	switch p.Mode {
	case paginationPage:
		p.PageParam = cmp.Or(p.PageParam, "page")
		if p.InitialPage == nil {
			p.InitialPage = new(1)
		} else if *p.InitialPage != 0 && *p.InitialPage != 1 {
			return badRequest("'pagination.initialPage' must be 0 or 1")
		}
	case paginationOffset:
		p.OffsetParam = cmp.Or(p.OffsetParam, "offset")
		if p.InitialOffset != nil && *p.InitialOffset < 0 {
			return badRequest("'pagination.initialOffset' must not be negative")
		}
	case paginationCursor:
		p.CursorParam = cmp.Or(p.CursorParam, "cursor")
	}

	if p.Mode == paginationPage || p.Mode == paginationOffset {
		switch p.Completion {
		case "", completionEmpty:
			p.Completion = completionEmpty
		case completionShort:
			if p.SizeParam == "" {
				return badRequest("'pagination.completion: short' requires 'pagination.sizeParam'")
			}
			p.Completion = completionShort
		default:
			return badRequest("'pagination.completion' must be %q or %q", completionEmpty, completionShort)
		}
	}

	// Pagination parameters must be distinct from each other and from the
	// static query parameters.
	seen := map[string]bool{}
	for _, name := range []string{p.SizeParam, p.PageParam, p.OffsetParam, p.CursorParam} {
		switch {
		case name == "":
		case cfg.query.Has(name):
			return badRequest("static query parameter %q conflicts with pagination", name)
		case seen[name]:
			return badRequest("pagination query parameter %q is used more than once", name)
		}
		seen[name] = true
	}

	if p.InitialPage == nil {
		p.InitialPage = new(int)
	}
	if p.InitialOffset == nil {
		p.InitialOffset = new(int)
	}
	cfg.pagination = p
	return nil
}

// validHeaderName reports whether name is an RFC 9110 token.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if c := value[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}
