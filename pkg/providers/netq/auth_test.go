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

package netq

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// newTestProvider returns a provider for server. When trustServer is set, the
// server's self-signed certificate is passed as the caCert parameter.
func newTestProvider(t *testing.T, server *httptest.Server, trustServer bool) *Provider {
	t.Helper()
	return loadTestProvider(t, server, trustServer, false)
}

func loadTestProvider(t *testing.T, server *httptest.Server, trustServer, insecureSkipVerify bool) *Provider {
	t.Helper()
	params := map[string]any{"apiUrl": server.URL}
	if trustServer && server.Certificate() != nil {
		params["caCert"] = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	}
	creds := map[string]any{"username": "fake-user", "password": "fake-password"}
	if insecureSkipVerify {
		creds["insecureSkipVerify"] = true
	}
	p, err := Loader(context.Background(), providers.Config{
		Params: params,
		Creds:  creds,
	})
	require.Nil(t, err)
	return p.(*Provider)
}

// newNetqServer starts a self-signed TLS server that serves the NetQ login,
// premises selection, topology and NVLink Management endpoints, and records the
// request paths in the order they arrive.
func newNetqServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	graphData, err := os.ReadFile("../../../tests/output/netq/topologyGraph.json")
	require.NoError(t, err)
	paths := &[]string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*paths = append(*paths, r.URL.Path)
		switch r.URL.Path {
		case "/" + LoginURL:
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Empty(t, r.Header.Get("Authorization"))
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			var body map[string]string
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, map[string]string{"username": "fake-user", "password": "fake-password"}, body)
			_, _ = io.WriteString(w, `{"access_token":"fake-login-token","premises":[{"config_key_viewed":false,"opid":9},{"config_key_viewed":true,"opid":7}]}`)
		case "/" + OpIdURL + "/7":
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "Bearer fake-login-token", r.Header.Get("Authorization"))
			_, _ = io.WriteString(w, `{"access_token":"fake-premises-token"}`)
		case "/" + TopologyURL:
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Equal(t, "Bearer fake-premises-token", r.Header.Get("Authorization"))
			assert.Equal(t, "0", r.URL.Query().Get("timestamp"))
			_, _ = w.Write(graphData)
		case "/" + ComputeURL:
			assert.Equal(t, http.MethodGet, r.Method)
			user, password, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "fake-user", user)
			assert.Equal(t, "fake-password", password)
			_, _ = io.WriteString(w, `[{"Name":"dgx-01","DomainUUID":"domain-1"}]`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, paths
}

// requireFullTopology runs a topology request and checks that all four NetQ
// requests succeeded, in order.
func requireFullTopology(t *testing.T, p *Provider, paths *[]string) {
	t.Helper()
	graph, httpErr := p.GenerateTopologyConfig(context.Background(), nil,
		[]topology.ComputeInstances{{Instances: map[string]string{"node21": "dgx-01"}}})
	require.Nil(t, httpErr)
	require.NotEmpty(t, graph.Tiers.Vertices)
	require.NotEmpty(t, graph.Domains, "NVLink domain discovery must succeed")
	require.Equal(t, []string{"/" + LoginURL, "/" + OpIdURL + "/7", "/" + TopologyURL, "/" + ComputeURL}, *paths)
}

func TestAuthenticationFlow(t *testing.T) {
	server, paths := newNetqServer(t)
	requireFullTopology(t, newTestProvider(t, server, true), paths)
}

func TestAuthenticationErrorStatusPreserved(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, "/"+LoginURL, r.URL.Path)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "login rejected")
	}))
	defer server.Close()
	p := newTestProvider(t, server, true)
	_, err := p.getNetworkTree(context.Background(), nil)
	require.Equal(t, http.StatusUnauthorized, err.Code())
	require.EqualError(t, err, "NetQ login: authentication failed: HTTP request failed")
	require.Equal(t, 1, calls)
}

func TestSharedTokenAcquisitionFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		selection bool
		status    int
		body      string
		expected  int
	}{
		{"empty login", false, 200, "", 502},
		{"malformed login", false, 200, "invalid", 502},
		{"missing token", false, 200, `{}`, 502},
		{"invalid premises", false, 200, `{"access_token":"fake-token","premises":{}}`, 502},
		{"blank token", false, 200, `{"access_token":" "}`, 502},
		{"header injection", false, 200, `{"access_token":"fake\r\nheader"}`, 502},
		{"login outage", false, 503, "unavailable", 503},
		{"empty selection", true, 200, "", 502},
		{"malformed selection", true, 200, "invalid", 502},
		{"selection unauthorized", true, 401, "selection rejected", 401},
		{"selection outage", true, 503, "unavailable", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if tc.selection && r.URL.Path == "/"+LoginURL {
					_, _ = io.WriteString(w, `{"access_token":"fake-login-token","premises":[{"config_key_viewed":true,"opid":7}]}`)
					return
				}
				expectedPath := "/" + LoginURL
				if tc.selection {
					expectedPath = "/" + OpIdURL + "/7"
					assert.Equal(t, "Bearer fake-login-token", r.Header.Get("Authorization"))
				}
				assert.Equal(t, expectedPath, r.URL.Path)
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			p := newTestProvider(t, server, false)
			_, err := p.getNetworkTree(context.Background(), nil)
			require.NotNil(t, err)
			require.Equal(t, tc.expected, err.Code())
			prefix := "NetQ login: "
			if tc.selection {
				prefix = "NetQ premises selection: "
			}
			require.Contains(t, err.Error(), prefix)
			if tc.status != http.StatusOK {
				require.EqualError(t, err, prefix+"authentication failed: HTTP request failed")
			}
			expectedCalls := 1
			if tc.selection {
				expectedCalls++
			}
			require.Equal(t, expectedCalls, calls, "authentication failures must stop discovery without local retries")
		})
	}
}

// TestUntrustedCertificateRejected checks that each NetQ request phase that can
// be called on its own rejects a self-signed server whose CA is not configured,
// before the server receives credentials or a token.
// TestEveryRequestUsesProviderClient covers the topology fetch, which runs only
// after a successful premises selection.
func TestUntrustedCertificateRejected(t *testing.T) {
	for _, tc := range []struct {
		name    string
		call    func(p *Provider) *httperr.Error
		message string
	}{
		{
			name: "login",
			call: func(p *Provider) *httperr.Error {
				_, err := p.getNetworkTree(context.Background(), nil)
				return err
			},
			message: "NetQ login: authentication failed: HTTP request failed",
		},
		{
			name: "premises selection",
			call: func(p *Provider) *httperr.Error {
				root := &topology.Vertex{Vertices: make(map[string]*topology.Vertex)}
				return p.getPremisesTopology(context.Background(), nil, root, "fake-login-token", "7")
			},
			message: "NetQ premises selection: authentication failed: HTTP request failed",
		},
		{
			name: "NVLink Management",
			call: func(p *Provider) *httperr.Error {
				_, err := p.getNvlDomains(context.Background())
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			p := newTestProvider(t, server, false)

			err := tc.call(p)
			require.NotNil(t, err)
			require.Equal(t, http.StatusBadGateway, err.Code())
			if tc.message != "" {
				require.EqualError(t, err, tc.message)
			} else {
				require.Contains(t, err.Error(), "x509: certificate signed by unknown authority")
			}
			require.Zero(t, calls, "no request may reach a server with an untrusted certificate")
		})
	}
}

// recordingTransport records the path of every request sent through it.
type recordingTransport struct {
	base  http.RoundTripper
	paths []string
}

func (rt *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.paths = append(rt.paths, r.URL.Path)
	return rt.base.RoundTrip(r)
}

// TestEveryRequestUsesProviderClient checks that all four NetQ requests,
// including the topology fetch, go through the provider client, which carries
// the certificate verification settings. A request sent through any other
// client would be missing from the recorded paths, or fail against the
// self-signed server.
func TestEveryRequestUsesProviderClient(t *testing.T) {
	server, serverPaths := newNetqServer(t)
	p := newTestProvider(t, server, true)
	recorder := &recordingTransport{base: p.client.Transport}
	p.client.Transport = recorder

	requireFullTopology(t, p, serverPaths)
	require.Equal(t, *serverPaths, recorder.paths)
}

// TestInsecureSkipVerify checks that the insecureSkipVerify credential reaches
// every NetQ request: the login and premises selection, which go through the
// shared bearer helper, and the topology fetch and NVLink Management calls. The
// server's self-signed certificate is not trusted through caCert.
func TestInsecureSkipVerify(t *testing.T) {
	server, paths := newNetqServer(t)
	p := loadTestProvider(t, server, false, true)
	require.True(t, p.creds.InsecureSkipVerify)
	requireFullTopology(t, p, paths)
}
