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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// maxAttempts is the shared retry policy's attempt limit.
const maxAttempts = 5

// Placeholder credentials that cannot authenticate against anything real.
const (
	fakeClientID     = "fake-client-id"
	fakeClientSecret = "fake-client-secret"
	fakeAPIKey       = "fake-api-key"
)

type fixture struct {
	t      *testing.T
	server *httptest.Server
	mux    *nethttp.ServeMux
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	mux := nethttp.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	return &fixture{t: t, server: server, mux: mux}
}

func (f *fixture) url(path string) string { return f.server.URL + path }

// client is the production client from newHTTPClient, with only the transport
// swapped for the test server's, so tests exercise the real redirect policy.
func (f *fixture) client() *nethttp.Client {
	c := newHTTPClient()
	c.Transport = f.server.Client().Transport
	return c
}

func (f *fixture) provider(params map[string]any, s setup) *Provider {
	f.t.Helper()
	p, err := newProvider(s.config(params), f.client())
	require.Nil(f.t, err)
	p.backoff = func(*nethttp.Response, int) time.Duration { return time.Millisecond }
	return p
}

// setup is an endpoint and auth settings, which live in the provider
// parameters, and the credentials that go with them.
type setup struct{ endpoint, auth, creds map[string]any }

// config merges the endpoint and auth settings into a copy of params.
func (s setup) config(params map[string]any) providers.Config {
	merged := map[string]any{}
	for k, v := range params {
		merged[k] = v
	}
	if len(s.endpoint) != 0 {
		req := map[string]any{}
		if existing, ok := merged["request"].(map[string]any); ok {
			for k, v := range existing {
				req[k] = v
			}
		}
		for k, v := range s.endpoint {
			req[k] = v
		}
		merged["request"] = req
	}
	if s.auth != nil {
		merged["auth"] = s.auth
	}
	return providers.Config{Params: merged, Creds: s.creds}
}

// conn builds setup for the endpoint url with optional auth settings, and the
// secrets that go with them.
func conn(url string, auth, secrets map[string]any) setup {
	return setup{endpoint: map[string]any{"url": url}, auth: auth, creds: secrets}
}

func writeJSON(w nethttp.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func item(id string, path []string, domain string) map[string]any {
	m := map[string]any{"instance_id": id}
	if path != nil {
		m["network_path"] = path
	}
	if domain != "" {
		m["accelerator_domain"] = domain
	}
	return m
}

// regionItem is item with a response region.
func regionItem(id, region string, path []string, domain string) map[string]any {
	m := item(id, path, domain)
	m["region"] = region
	return m
}

// longPath returns n distinct switch IDs.
func longPath(n int) []string {
	p := make([]string, n)
	for i := range p {
		p[i] = fmt.Sprintf("s%d", i)
	}
	return p
}

func instances(region string, pairs ...string) []topology.ComputeInstances {
	m := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return []topology.ComputeInstances{{Region: region, Instances: m}}
}

// leafNodes returns node names under the given closest-first switch path.
func leafNodes(t *testing.T, g *topology.Graph, rootFirst ...string) []string {
	t.Helper()
	v := g.Tiers
	for _, id := range rootFirst {
		next, ok := v.Vertices[id]
		require.True(t, ok, "switch %q not found", id)
		v = next
	}
	var names []string
	for _, child := range v.Vertices {
		names = append(names, child.Name)
	}
	return names
}

func TestDefaultParserNoPagination(t *testing.T) {
	f := newFixture(t)
	f.mux.HandleFunc("/v1/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		require.Equal(t, "active", r.URL.Query().Get("status"))
		require.Equal(t, "application/json", r.Header.Get("Accept"))
		require.Empty(t, r.Header.Get("Authorization"))
		writeJSON(w, map[string]any{"items": []any{
			item("i-1", []string{"leaf-1", "spine-1"}, "nvl-1"),
			item("i-2", []string{"leaf-1", "spine-1"}, "nvl-1"),
			item("i-3", []string{"leaf-2", "spine-1"}, ""),
			item("i-4", nil, "nvl-2"),
			item("unrelated", []string{"leaf-9"}, ""),
		}})
	})
	p := f.provider(map[string]any{"request": map[string]any{
		"query": map[string]any{"status": "active"},
	}}, conn(f.url("/v1/nodes"), nil, nil))

	g, err := p.GenerateTopologyConfig(context.Background(), nil,
		instances("r1", "i-1", "n1", "i-2", "n2", "i-3", "n3", "i-4", "n4"))
	require.Nil(t, err)
	require.ElementsMatch(t, []string{"n1", "n2"}, leafNodes(t, g, "spine-1", "leaf-1"))
	require.ElementsMatch(t, []string{"n3"}, leafNodes(t, g, "spine-1", "leaf-2"))
	require.Len(t, g.Domains["nvl-1"], 2)
	require.Len(t, g.Domains["nvl-2"], 1)
	require.NotContains(t, g.Tiers.Vertices, "leaf-9")
}

func TestEmptyRequestDoesNoIO(t *testing.T) {
	f := newFixture(t)
	var calls atomic.Int32
	f.mux.HandleFunc("/", func(nethttp.ResponseWriter, *nethttp.Request) { calls.Add(1) })
	p := f.provider(nil, conn(f.url("/"), nil, nil))
	g, err := p.GenerateTopologyConfig(context.Background(), nil, nil)
	require.Nil(t, err)
	require.NotNil(t, g)
	require.Zero(t, calls.Load())
}

func TestCursorPagination(t *testing.T) {
	f := newFixture(t)
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		require.Equal(t, "2", r.URL.Query().Get("limit"))
		switch r.URL.Query().Get("cursor") {
		case "":
			writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf-1"}, "")}, "next_cursor": "c1"})
		case "c1":
			writeJSON(w, map[string]any{"items": []any{}, "next_cursor": "c2"})
		case "c2":
			writeJSON(w, map[string]any{"items": []any{item("i-2", []string{"leaf-2"}, "")}, "next_cursor": nil})
		default:
			t.Fatalf("unexpected cursor")
		}
	})
	p := f.provider(map[string]any{
		"pagination": map[string]any{"mode": "cursor", "sizeParam": "limit"},
	}, conn(f.url("/nodes"), nil, nil))
	size := 2
	g, err := p.GenerateTopologyConfig(context.Background(), &size, instances("", "i-1", "n1", "i-2", "n2"))
	require.Nil(t, err)
	require.Equal(t, []string{"n1"}, leafNodes(t, g, "leaf-1"))
	require.Equal(t, []string{"n2"}, leafNodes(t, g, "leaf-2"))
}

func TestCursorRepeatedFails(t *testing.T) {
	for _, tc := range []struct {
		name     string
		next     map[string]string // cursor sent -> next cursor returned
		wantCall int32
	}{
		{"immediate repeat", map[string]string{"": "a", "a": "a"}, 2},
		{"cycle", map[string]string{"": "a", "a": "b", "b": "a"}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var calls atomic.Int32
			f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
				calls.Add(1)
				writeJSON(w, map[string]any{"items": []any{}, "next_cursor": tc.next[r.URL.Query().Get("cursor")]})
			})
			p := f.provider(map[string]any{
				"pagination": map[string]any{"mode": "cursor"},
			}, conn(f.url("/nodes"), nil, nil))
			_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
			require.NotNil(t, err)
			require.Equal(t, nethttp.StatusBadGateway, err.Code())
			require.Contains(t, err.Error(), "already returned")
			require.Equal(t, tc.wantCall, calls.Load())
		})
	}
}

// mappedServer serves a custom response layout with page or offset pagination.
func mappedServer(f *fixture, all []map[string]any, param string) {
	f.mux.HandleFunc("/api", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		pos, _ := strconv.Atoi(r.URL.Query().Get(param))
		start := pos
		if param == "pg" {
			start = pos * size
		}
		end := min(start+size, len(all))
		if start > len(all) {
			start = end
		}
		writeJSON(w, map[string]any{"data": map[string]any{"machines": all[start:end]}})
	})
}

func mappedNodes(n int) []map[string]any {
	var all []map[string]any
	for i := range n {
		all = append(all, map[string]any{
			"hw":  map[string]any{"id": fmt.Sprintf("i-%d", i), "zone": "r1"},
			"net": map[string]any{"uplinks": []any{fmt.Sprintf("leaf-%d", i/2), "spine-0"}},
			"gpu": map[string]any{"nvl": "nvl-0"},
		})
	}
	return all
}

func mappingParsing() map[string]any {
	return map[string]any{
		"type":         "mapping",
		"itemsPointer": "/data/machines",
		"fields": map[string]any{
			"identity":          "/hw/id",
			"region":            "/hw/zone",
			"networkPath":       "/net/uplinks",
			"acceleratorDomain": "/gpu/nvl",
		},
	}
}

func TestPageAndOffsetPaginationWithMapping(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pagination map[string]any
		param      string
	}{
		{"page", map[string]any{"mode": "page", "pageParam": "pg", "initialPage": 0, "sizeParam": "per_page"}, "pg"},
		{"offset", map[string]any{"mode": "offset", "offsetParam": "skip", "sizeParam": "per_page"}, "skip"},
		{"page-short", map[string]any{"mode": "page", "pageParam": "pg", "initialPage": 0, "sizeParam": "per_page", "completion": "short"}, "pg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			mappedServer(f, mappedNodes(5), tc.param)
			p := f.provider(map[string]any{
				"pagination": tc.pagination,
				"parsing":    mappingParsing(),
			}, conn(f.url("/api"), nil, nil))
			size := 2
			g, err := p.GenerateTopologyConfig(context.Background(), &size,
				instances("r1", "i-0", "n0", "i-1", "n1", "i-4", "n4"))
			require.Nil(t, err)
			require.ElementsMatch(t, []string{"n0", "n1"}, leafNodes(t, g, "spine-0", "leaf-0"))
			require.ElementsMatch(t, []string{"n4"}, leafNodes(t, g, "spine-0", "leaf-2"))
			require.Len(t, g.Domains["nvl-0"], 3)
		})
	}
}

func TestMaxPages(t *testing.T) {
	f := newFixture(t)
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		writeJSON(w, map[string]any{"items": []any{item("x"+r.URL.Query().Get("page"), []string{"l"}, "")}})
	})
	p := f.provider(map[string]any{
		"pagination": map[string]any{"mode": "page"},
	}, conn(f.url("/nodes"), nil, nil))
	p.cfg.maxPages = 3
	_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusBadGateway, err.Code())
	require.Contains(t, err.Error(), "exceeded 3 pages")
}

func TestStaticAuth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		auth   map[string]any
		creds  map[string]any
		header string
		want   string
	}{
		{"basic", map[string]any{"type": "basic"}, map[string]any{"username": "u", "password": "p"},
			"Authorization", "Basic dTpw"},
		{"apiKey", map[string]any{"type": "apiKey", "headerName": "X-API-Key"}, map[string]any{"apiKey": fakeAPIKey},
			"X-Api-Key", fakeAPIKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
				require.Equal(t, tc.want, r.Header.Get(tc.header))
				writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf"}, "")}})
			})
			p := f.provider(nil, conn(f.url("/nodes"), tc.auth, tc.creds))
			_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
			require.Nil(t, err)
		})
	}
}

func TestOAuth2TokenReusedAcrossPagesAndRetries(t *testing.T) {
	f := newFixture(t)
	var tokens, pages atomic.Int32
	f.mux.HandleFunc("/token", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		user, pass, ok := r.BasicAuth()
		require.True(t, ok)
		require.Equal(t, fakeClientID, user)
		require.Equal(t, fakeClientSecret, pass)
		n := tokens.Add(1)
		writeJSON(w, map[string]any{"access_token": fmt.Sprintf("tok-%d", n), "token_type": "Bearer", "expires_in": 3600})
	})
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		require.Equal(t, "Bearer tok-1", r.Header.Get("Authorization"))
		n := pages.Add(1)
		if n == 1 {
			w.WriteHeader(nethttp.StatusServiceUnavailable)
			return
		}
		if r.URL.Query().Get("page") == "1" {
			writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf"}, "")}})
			return
		}
		writeJSON(w, map[string]any{"items": []any{}})
	})
	p := f.provider(map[string]any{
		"pagination": map[string]any{"mode": "page"},
	}, conn(f.url("/nodes"), map[string]any{"type": "oauth2", "oauth2": map[string]any{
		"tokenUrl": f.url("/token"), "scopes": []any{"topology.read"},
	}}, map[string]any{"clientId": fakeClientID, "clientSecret": fakeClientSecret}))
	_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.Nil(t, err)
	require.EqualValues(t, 1, tokens.Load())
	require.EqualValues(t, 3, pages.Load())
}

func TestBearerLoginOncePerInvocation(t *testing.T) {
	f := newFixture(t)
	var logins atomic.Int32
	f.mux.HandleFunc("/login", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		require.Equal(t, nethttp.MethodPost, r.Method)
		var body map[string]string
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, map[string]string{"user": "svc", "secret": "fake"}, body)
		n := logins.Add(1)
		writeJSON(w, map[string]any{"data": map[string]any{"jwt": fmt.Sprintf("jwt-%d", n)}})
	})
	var expect atomic.Value
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		require.Equal(t, "Bearer "+expect.Load().(string), r.Header.Get("Authorization"))
		if r.URL.Query().Get("cursor") == "" {
			writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf"}, "")}, "next_cursor": "c"})
			return
		}
		writeJSON(w, map[string]any{"items": []any{}})
	})
	p := f.provider(map[string]any{
		"pagination": map[string]any{"mode": "cursor"},
	}, conn(f.url("/nodes"), map[string]any{"type": "bearer", "bearer": map[string]any{
		"url": f.url("/login"), "tokenPointer": "/data/jwt",
	}}, map[string]any{"user": "svc", "secret": "fake"}))

	expect.Store("jwt-1")
	_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.Nil(t, err)
	expect.Store("jwt-2")
	_, err = p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.Nil(t, err)
	require.EqualValues(t, 2, logins.Load())
}

// seqAuth issues a new token on every call, like a source that renews tokens
// that expired during a retry wait. failOn, when positive, makes that call fail.
type seqAuth struct {
	calls  int
	failOn int
	err    *httperr.Error
}

func (a *seqAuth) header(context.Context) (string, *httperr.Error) {
	a.calls++
	if a.failOn == a.calls {
		return "", a.err
	}
	return fmt.Sprintf("Bearer tok-%d", a.calls), nil
}

func TestAuthHeaderResolvedBeforeEachAttempt(t *testing.T) {
	f := newFixture(t)
	var seen []string
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if len(seen) == 1 {
			w.WriteHeader(nethttp.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]any{"items": []any{}})
	})
	p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
	p.cfg.authHeader = "Authorization"
	auth := &seqAuth{}
	_, err := p.get(context.Background(), auth, "")
	require.Nil(t, err)
	require.Equal(t, []string{"Bearer tok-1", "Bearer tok-2"}, seen)
}

func TestAuthFailureOnRetryIsNotRetried(t *testing.T) {
	f := newFixture(t)
	var gets atomic.Int32
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		gets.Add(1)
		w.WriteHeader(nethttp.StatusServiceUnavailable)
	})
	p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
	auth := &seqAuth{failOn: 2, err: httperr.NewError(nethttp.StatusServiceUnavailable, "token endpoint unavailable")}
	_, err := p.get(context.Background(), auth, "")
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusServiceUnavailable, err.Code())
	require.Equal(t, "token endpoint unavailable", err.Error())
	require.Equal(t, 2, auth.calls, "the failed refresh is not retried")
	require.EqualValues(t, 1, gets.Load())
}

func TestAuthFailurePreservesStatus(t *testing.T) {
	f := newFixture(t)
	var nodes atomic.Int32
	f.mux.HandleFunc("/token", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		w.WriteHeader(nethttp.StatusUnauthorized)
	})
	f.mux.HandleFunc("/nodes", func(nethttp.ResponseWriter, *nethttp.Request) { nodes.Add(1) })
	p := f.provider(nil, conn(f.url("/nodes"),
		map[string]any{"type": "oauth2", "oauth2": map[string]any{"tokenUrl": f.url("/token")}},
		map[string]any{"clientId": fakeClientID, "clientSecret": fakeClientSecret}))
	_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusUnauthorized, err.Code())
	require.NotContains(t, err.Error(), fakeClientSecret)
	require.Zero(t, nodes.Load())
}

func TestUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		handler  func(calls int32, w nethttp.ResponseWriter)
		wantCode int
		wantCall int32
	}{
		{"retry then succeed", func(calls int32, w nethttp.ResponseWriter) {
			if calls < 3 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(nethttp.StatusTooManyRequests)
				return
			}
			writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf"}, "")}})
		}, 0, 3},
		// Upstream statuses are passed through.
		{"no retry on 404", func(_ int32, w nethttp.ResponseWriter) { w.WriteHeader(nethttp.StatusNotFound) },
			nethttp.StatusNotFound, 1},
		{"retries 500", func(_ int32, w nethttp.ResponseWriter) { w.WriteHeader(nethttp.StatusInternalServerError) },
			nethttp.StatusInternalServerError, maxAttempts},
		{"upstream 504 retried", func(_ int32, w nethttp.ResponseWriter) { w.WriteHeader(nethttp.StatusGatewayTimeout) },
			nethttp.StatusGatewayTimeout, maxAttempts},
		{"retries exhausted", func(_ int32, w nethttp.ResponseWriter) { w.WriteHeader(nethttp.StatusBadGateway) },
			nethttp.StatusBadGateway, maxAttempts},
		{"interrupted body then succeed", func(calls int32, w nethttp.ResponseWriter) {
			if calls < 2 {
				writeTruncated(w)
				return
			}
			writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf"}, "")}})
		}, 0, 2},
		{"interrupted body exhausted", func(_ int32, w nethttp.ResponseWriter) { writeTruncated(w) },
			nethttp.StatusBadGateway, maxAttempts},
		{"redirect rejected", func(_ int32, w nethttp.ResponseWriter) {
			w.Header().Set("Location", "https://elsewhere.invalid/")
			w.WriteHeader(nethttp.StatusFound)
		}, nethttp.StatusBadGateway, 1},
		{"invalid JSON", func(_ int32, w nethttp.ResponseWriter) { _, _ = io.WriteString(w, "not json") },
			nethttp.StatusBadGateway, 1},
		{"items not array", func(_ int32, w nethttp.ResponseWriter) { writeJSON(w, map[string]any{"items": "x"}) },
			nethttp.StatusBadGateway, 1},
		{"too large", func(_ int32, w nethttp.ResponseWriter) {
			_, _ = io.WriteString(w, `{"items":[`+strings.Repeat(" ", 2048)+`]}`)
		}, nethttp.StatusBadGateway, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			var calls atomic.Int32
			f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
				tc.handler(calls.Add(1), w)
			})
			p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
			p.cfg.maxResponseBytes = 1024
			_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
			if tc.wantCode == 0 {
				require.Nil(t, err)
			} else {
				require.NotNil(t, err)
				require.Equal(t, tc.wantCode, err.Code())
				require.NotContains(t, err.Error(), f.server.URL)
			}
			require.Equal(t, tc.wantCall, calls.Load())
		})
	}
}

// writeTruncated sends a 200 whose body is shorter than its Content-Length,
// so the client sees the connection drop while reading the body.
func writeTruncated(w nethttp.ResponseWriter) {
	w.Header().Set("Content-Length", "100")
	w.WriteHeader(nethttp.StatusOK)
	_, _ = io.WriteString(w, `{"items":[`)
}

func TestAttemptTimeoutIsRetried(t *testing.T) {
	f := newFixture(t)
	var gets atomic.Int32
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if gets.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"l"}, "")}})
	})
	p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
	client := *p.client
	client.Timeout = 300 * time.Millisecond
	p.client = &client
	g, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.Nil(t, err)
	require.ElementsMatch(t, []string{"n1"}, leafNodes(t, g, "l"))
	require.EqualValues(t, 2, gets.Load())
}

func TestCancellationAndTimeout(t *testing.T) {
	f := newFixture(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.mux.HandleFunc("/nodes", func(_ nethttp.ResponseWriter, r *nethttp.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})

	p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
	p.cfg.timeout = 50 * time.Millisecond
	_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("", "i-1", "n1"))
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusGatewayTimeout, err.Code())

	p = f.provider(nil, conn(f.url("/nodes"), nil, nil))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = p.GenerateTopologyConfig(ctx, nil, instances("", "i-1", "n1"))
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusRequestTimeout, err.Code())
}

func TestMissingNodes(t *testing.T) {
	f := newFixture(t)
	f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		writeJSON(w, map[string]any{"items": []any{item("i-1", []string{"leaf"}, "")}})
	})
	cis := instances("", "i-1", "n1", "i-2", "n2")

	p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
	_, err := p.GenerateTopologyConfig(context.Background(), nil, cis)
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusBadGateway, err.Code())
	require.Contains(t, err.Error(), "n2")

	p = f.provider(map[string]any{"missingNodes": "warn"}, conn(f.url("/nodes"), nil, nil))
	g, err := p.GenerateTopologyConfig(context.Background(), nil, cis)
	require.Nil(t, err)
	require.Equal(t, []string{"n2"}, leafNodes(t, g, topology.NoTopology))
}

func TestMatchingAndTopologyValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		items []any
		cis   []topology.ComputeInstances
		want  string // empty means success
	}{
		{"duplicate identical", []any{item("i-1", []string{"l"}, ""), item("i-1", []string{"l"}, "")},
			instances("", "i-1", "n1"), "more than once"},
		{"duplicate unrelated ok", []any{item("x", []string{"l"}, ""), item("x", []string{"l"}, ""), item("i-1", []string{"l"}, "")},
			instances("", "i-1", "n1"), ""},
		{"invalid unrelated field ok", []any{map[string]any{"instance_id": "x", "network_path": "bad"}, item("i-1", []string{"l"}, "")},
			instances("", "i-1", "n1"), ""},
		{"invalid matched field", []any{map[string]any{"instance_id": "i-1", "network_path": []any{"l", 3}}},
			instances("", "i-1", "n1"), "element 1"},
		{"invalid identity anywhere", []any{map[string]any{"instance_id": 7}, item("i-1", []string{"l"}, "")},
			instances("", "i-1", "n1"), "identity"},
		{"no topology", []any{item("i-1", nil, "")}, instances("", "i-1", "n1"), "neither"},
		{"region mismatch", []any{map[string]any{"instance_id": "i-1", "region": "r2", "network_path": []any{"l"}}},
			instances("r1", "i-1", "n1"), "does not match"},
		{"region match", []any{map[string]any{"instance_id": "i-1", "region": "r1", "network_path": []any{"l"}}},
			instances("r1", "i-1", "n1"), ""},
		{"conflicting parents", []any{item("i-1", []string{"leaf", "spine-a"}, ""), item("i-2", []string{"leaf", "spine-b"}, "")},
			instances("", "i-1", "n1", "i-2", "n2"), "conflicting paths"},
		{"root vs non-root", []any{item("i-1", []string{"leaf"}, ""), item("i-2", []string{"leaf", "spine"}, "")},
			instances("", "i-1", "n1", "i-2", "n2"), "conflicting paths"},
		{"different lengths consistent", []any{item("i-1", []string{"leaf", "spine", "core"}, ""), item("i-2", []string{"spine", "core"}, "")},
			instances("", "i-1", "n1", "i-2", "n2"), ""},
		{"repeated switch", []any{item("i-1", []string{"a", "b", "a"}, "")}, instances("", "i-1", "n1"), "more than once"},
		{"repeated adjacent switch", []any{item("i-1", []string{"a", "a"}, "")}, instances("", "i-1", "n1"), "more than once"},
		{"repeated switch in long path", []any{item("i-1", append(longPath(500), "s0"), "")}, instances("", "i-1", "n1"), "more than once"},
		{"long path without repeats", []any{item("i-1", longPath(500), "")}, instances("", "i-1", "n1"), ""},
		{"switch is instance", []any{item("i-1", []string{"i-2"}, ""), item("i-2", []string{"x"}, "")},
			instances("", "i-1", "n1", "i-2", "n2"), "requested instance ID"},
		{"reserved switch", []any{item("i-1", []string{topology.NoTopology}, "")}, instances("", "i-1", "n1"), "reserved"},
		{"switch across regions", []any{item("i-1", []string{"leaf"}, ""), item("i-2", []string{"leaf"}, "")},
			append(instances("r1", "i-1", "n1"), instances("r2", "i-2", "n2")...), "regions"},
		{"domain across regions", []any{item("i-1", nil, "d"), item("i-2", nil, "d")},
			append(instances("r1", "i-1", "n1"), instances("r2", "i-2", "n2")...), "regions"},
		{"switch across response regions", []any{regionItem("i-1", "r1", []string{"leaf"}, ""), regionItem("i-2", "r2", []string{"leaf"}, "")},
			instances("", "i-1", "n1", "i-2", "n2"), "regions"},
		{"domain across response regions", []any{regionItem("i-1", "r1", nil, "d"), regionItem("i-2", "r2", nil, "d")},
			instances("", "i-1", "n1", "i-2", "n2"), "regions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.mux.HandleFunc("/nodes", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
				writeJSON(w, map[string]any{"items": tc.items})
			})
			p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
			_, err := p.GenerateTopologyConfig(context.Background(), nil, tc.cis)
			if tc.want == "" {
				require.Nil(t, err)
				return
			}
			require.NotNil(t, err)
			require.Equal(t, nethttp.StatusBadGateway, err.Code())
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestRequestedInstanceValidation(t *testing.T) {
	f := newFixture(t)
	p := f.provider(nil, conn(f.url("/nodes"), nil, nil))
	for name, cis := range map[string][]topology.ComputeInstances{
		"empty id":         instances("", "", "n1"),
		"reserved id":      instances("", topology.NoTopology, "n1"),
		"id across region": append(instances("r1", "i-1", "n1"), instances("r2", "i-1", "n2")...),
		"node twice":       instances("", "i-1", "n1", "i-2", "n1"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := p.GenerateTopologyConfig(context.Background(), nil, cis)
			require.NotNil(t, err)
			require.Equal(t, nethttp.StatusBadRequest, err.Code())
		})
	}
}

// Separate provider loads must reuse connections instead of retaining an idle
// pool for each short-lived provider.
func TestHTTPClientsReuseConnections(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	server.Config.ConnState = func(_ net.Conn, state nethttp.ConnState) {
		if state == nethttp.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	t.Cleanup(server.Close)

	for range 3 {
		client := newHTTPClient()
		resp, err := client.Get(server.URL)
		require.NoError(t, err)
		_, readErr := io.Copy(io.Discard, resp.Body)
		closeErr := resp.Body.Close()
		require.NoError(t, readErr)
		require.NoError(t, closeErr)
	}
	require.EqualValues(t, 1, connections.Load())
}

func TestLoaderValidation(t *testing.T) {
	const u = "https://topology.example.invalid/v1/nodes"
	plain := conn(u, nil, nil)
	oauth := map[string]any{"type": "oauth2", "oauth2": map[string]any{"tokenUrl": "https://id.example.invalid/token"}}
	oauthSecrets := map[string]any{"clientId": fakeClientID, "clientSecret": fakeClientSecret}
	apiKey := map[string]any{"type": "apiKey", "headerName": "X-API-Key"}
	withHeaders := func(h map[string]any) map[string]any { return map[string]any{"request": map[string]any{"headers": h}} }

	for _, tc := range []struct {
		name   string
		params map[string]any
		conn   setup
		want   string
	}{
		{"valid minimal", nil, plain, ""},
		{"valid oauth2", nil, conn(u, oauth, oauthSecrets), ""},

		// Endpoint, auth and credentials
		{"no endpoint", nil, setup{}, "'request.url' is required"},
		{"credentials without endpoint", nil, setup{creds: map[string]any{"apiKey": fakeAPIKey}}, "'request.url' is required"},
		{"missing url", nil, setup{auth: apiKey, creds: map[string]any{"apiKey": fakeAPIKey}}, "'request.url' is required"},
		{"http url", nil, conn("http://x.invalid/", nil, nil), "HTTPS"},
		{"url with query", nil, conn(u+"?a=b", nil, nil), "query"},
		{"url with userinfo", nil, conn("https://user:pw@x.invalid/", nil, nil), "user information"},
		{"secret in auth", nil, setup{endpoint: map[string]any{"url": u}, auth: map[string]any{"type": "none", "apiKey": fakeAPIKey}}, "apiKey"},
		{"non-string secret", nil, conn(u, apiKey, map[string]any{"apiKey": 5}), "apiKey"},
		{"auth without type", nil, conn(u, map[string]any{"headerName": "X"}, nil), "auth.type"},
		{"auth unknown type", nil, conn(u, map[string]any{"type": "kerberos"}, nil), "unsupported"},
		{"auth unknown field", nil, conn(u, map[string]any{"type": "none", "clientSecret": "x"}, nil), "clientSecret"},
		{"auth mismatched block", nil, conn(u, map[string]any{
			"type": "basic", "oauth2": map[string]any{"tokenUrl": "https://x.invalid/"},
		}, map[string]any{"username": "u", "password": "p"}), "oauth2"},
		{"oauth2 missing block", nil, conn(u, map[string]any{"type": "oauth2"}, oauthSecrets), "OAuth2 requires type oauth2 and only the oauth2 configuration block"},
		{"bearer missing block", nil, conn(u, map[string]any{"type": "bearer"}, map[string]any{"user": "u"}), "bearer authentication requires type bearer and only the bearer configuration block"},
		{"oauth2 missing secret", nil, conn(u, oauth, map[string]any{"clientId": fakeClientID}), "clientSecret"},
		{"basic missing password", nil, conn(u, map[string]any{"type": "basic"}, map[string]any{"username": "u"}), "password"},
		{"apiKey missing header", nil, conn(u, map[string]any{"type": "apiKey"}, map[string]any{"apiKey": fakeAPIKey}), "headerName"},
		{"bearer missing pointer", nil, conn(u, map[string]any{
			"type": "bearer", "bearer": map[string]any{"url": "https://x.invalid/login"},
		}, map[string]any{"user": "u"}), "tokenPointer"},
		{"bearer empty credentials", nil, conn(u, map[string]any{
			"type": "bearer", "bearer": map[string]any{"url": "https://x.invalid/login", "tokenPointer": "/t"},
		}, nil), "credentials"},

		// Parameters
		{"unknown field", map[string]any{"bogus": 1}, plain, "bogus"},
		{"post", map[string]any{"request": map[string]any{"method": "POST"}}, plain, "GET"},
		{"body", map[string]any{"request": map[string]any{"body": "{}"}}, plain, "body"},
		{"static authorization", withHeaders(map[string]any{"authorization": "x"}), plain, "credentials"},
		{"static api key header", withHeaders(map[string]any{"x-api-key": "x"}),
			conn(u, apiKey, map[string]any{"apiKey": fakeAPIKey}), "conflicts"},
		{"duplicate header case", withHeaders(map[string]any{"X-Tenant": "a", "x-tenant": "b"}), plain, "X-Tenant"},
		{"query conflicts with pagination", map[string]any{
			"request":    map[string]any{"query": map[string]any{"cursor": "x"}},
			"pagination": map[string]any{"mode": "cursor"},
		}, plain, "conflicts"},
		{"bad mode", map[string]any{"pagination": map[string]any{"mode": "magic"}}, plain, "mode"},
		{"cursorParam in page mode", map[string]any{"pagination": map[string]any{"mode": "page", "cursorParam": "c"}}, plain, "cursorParam"},
		{"sizeParam with none", map[string]any{"pagination": map[string]any{"sizeParam": "limit"}}, plain, "sizeParam"},
		{"initialPage 2", map[string]any{"pagination": map[string]any{"mode": "page", "initialPage": 2}}, plain, "initialPage"},
		{"short without size", map[string]any{"pagination": map[string]any{"mode": "page", "completion": "short"}}, plain, "sizeParam"},
		{"default parser with fields", map[string]any{"parsing": map[string]any{"fields": map[string]any{"identity": "/id"}}}, plain, "mapping"},
		{"mapping without identity", map[string]any{"parsing": map[string]any{
			"type": "mapping", "itemsPointer": "/items", "fields": map[string]any{"networkPath": "/p"},
		}}, plain, "identity"},
		{"mapping bad pointer", map[string]any{"parsing": map[string]any{
			"type": "mapping", "itemsPointer": "items", "fields": map[string]any{"identity": "/id", "networkPath": "/p"},
		}}, plain, "itemsPointer"},
		{"mapping cursor missing nextCursor", map[string]any{"pagination": map[string]any{"mode": "cursor"}, "parsing": map[string]any{
			"type": "mapping", "itemsPointer": "", "fields": map[string]any{"identity": "/id", "networkPath": "/p"},
		}}, plain, "nextCursor"},
		{"nextCursor without cursor mode", map[string]any{"parsing": map[string]any{
			"type": "mapping", "itemsPointer": "", "fields": map[string]any{"identity": "/id", "networkPath": "/p", "nextCursor": "/n"},
		}}, plain, "nextCursor"},
		{"missingNodes bad", map[string]any{"missingNodes": "ignore"}, plain, "missingNodes"},
		{"timeout not a parameter", map[string]any{"timeout": "5m"}, plain, "timeout"},
		{"maxResponseBytes not a parameter", map[string]any{"maxResponseBytes": 1024}, plain, "maxResponseBytes"},
		{"maxPages not a parameter", map[string]any{"pagination": map[string]any{"mode": "page", "maxPages": 5}}, plain, "maxPages"},
		{"trimTiers above two", map[string]any{"trimTiers": 5}, plain, ""},
		{"trimTiers negative", map[string]any{"trimTiers": -1}, plain, "trimTiers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Loader(context.Background(), tc.conn.config(tc.params))
			if tc.want == "" {
				require.Nil(t, err)
				return
			}
			require.NotNil(t, err)
			require.Equal(t, nethttp.StatusBadRequest, err.Code(), err.Error())
			require.Contains(t, err.Error(), tc.want)
			assertNoSecrets(t, err)
		})
	}
}

func assertNoSecrets(t *testing.T, err *httperr.Error) {
	t.Helper()
	for _, secret := range []string{fakeClientSecret, fakeAPIKey} {
		require.NotContains(t, err.Error(), secret)
	}
}

// Params and credentials arrive as JSON (node observer, API
// requests) or YAML (config file, credentials file).
func TestLoaderAcceptsJSONAndYAML(t *testing.T) {
	const jsonParams = `{
	  "request": {"url": "https://topology.example.invalid/v1/nodes", "headers": {"Accept": "application/json"}},
	  "auth": {"type": "oauth2", "oauth2": {"tokenUrl": "https://id.example.invalid/token", "scopes": ["topology.read"]}},
	  "pagination": {"mode": "page", "initialPage": 0, "sizeParam": "limit"},
	  "parsing": {"type": "mapping", "itemsPointer": "/data", "fields": {"identity": "/id", "networkPath": "/path"}},
	  "trimTiers": 5
	}`
	const jsonCreds = `{"clientId": "` + fakeClientID + `", "clientSecret": "` + fakeClientSecret + `"}`
	var params, creds map[string]any
	require.NoError(t, json.Unmarshal([]byte(jsonParams), &params))
	require.NoError(t, json.Unmarshal([]byte(jsonCreds), &creds))
	p, err := Loader(context.Background(), providers.Config{Params: params, Creds: creds})
	require.Nil(t, err)
	cfg := p.(*Provider).cfg
	require.Equal(t, "https://topology.example.invalid/v1/nodes", cfg.url.String())
	require.Equal(t, 0, *cfg.pagination.InitialPage)
	require.Equal(t, 5, cfg.trimTiers)

	const yamlParams = `
request:
  url: https://topology.example.com/v1/nodes
auth:
  type: apiKey
  headerName: X-API-Key
pagination:
  mode: offset
  initialOffset: 0
  sizeParam: limit
`
	const yamlCreds = `apiKey: ` + fakeAPIKey + "\n"
	params, creds = nil, nil
	require.NoError(t, yaml.Unmarshal([]byte(yamlParams), &params))
	require.NoError(t, yaml.Unmarshal([]byte(yamlCreds), &creds))
	_, err = Loader(context.Background(), providers.Config{Params: params, Creds: creds})
	require.Nil(t, err)
}
