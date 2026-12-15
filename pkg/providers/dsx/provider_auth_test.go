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

package dsx

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
)

func TestClientCredentials(t *testing.T) {
	// The handlers run on server goroutines, so mu guards what they record.
	var (
		mu                            sync.Mutex
		tokenCalls                    int
		gotPath, gotAuth, gotPageSize string
	)

	// httpauth accepts only https token URLs, so the IdP is a TLS server and the
	// provider's token client trusts it.
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokenCalls++
		mu.Unlock()
		user, pass, _ := r.BasicAuth()
		if user != "id" || pass != "secret" {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"tok","token_type":"bearer","expires_in":900}`))
	}))
	defer idp.Close()
	oldClient, oldAPI := oauthHTTPClient, apiHTTPClient
	oauthHTTPClient = idp.Client()
	defer func() { oauthHTTPClient, apiHTTPClient = oldClient, oldAPI }()

	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath, gotAuth, gotPageSize = r.URL.EscapedPath(), r.Header.Get("Authorization"), r.URL.Query().Get("page_size")
		mu.Unlock()
		w.Write([]byte(`{"switches":[{"leaf1":{"nodes":[{"node_id":"n1"}]}}]}`))
	}))
	defer api.Close()
	apiHTTPClient = api.Client()

	p, herr := Loader(context.Background(), providersConfig(map[string]any{
		"base_url": api.URL, "vpc_id": "vpc-1",
	}, map[string]any{"client_id": "id", "client_secret": "secret", "token_url": idp.URL + "/token", "scopes": []any{"a", "b"}}))
	if herr != nil {
		t.Fatal(herr)
	}
	prov := p.(*Provider)
	// One client is one generation: its pages share a cached token, while each
	// generation (factory call) starts with a fresh token source.
	c, _ := prov.clientFactory()
	for i := 0; i < 2; i++ {
		if _, err := c.GetTopology(context.Background(), prov.vpcID, 5000, ""); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	if gotPath != "/v1/topology/vpcs/vpc-1/nodes" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("auth header = %q", gotAuth)
	}
	if gotPageSize != "1000" {
		t.Errorf("page_size = %q, want clamp to 1000", gotPageSize)
	}
	if tokenCalls != 1 {
		t.Errorf("token endpoint called %d times, want 1 (cached)", tokenCalls)
	}
	mu.Unlock()

	// The token endpoint rejects the client (401): a token failure is always a 502,
	// never the endpoint's own status.
	p, herr = Loader(context.Background(), providersConfig(map[string]any{
		"base_url": api.URL, "vpc_id": "vpc-1",
	}, map[string]any{"client_id": "id", "client_secret": "wrong", "token_url": idp.URL + "/token"}))
	if herr != nil {
		t.Fatal(herr)
	}
	prov = p.(*Provider)
	c, _ = prov.clientFactory()
	_, err := c.GetTopology(context.Background(), prov.vpcID, 0, "")
	var he *httperr.Error
	if !errors.As(err, &he) || he.Code() != http.StatusBadGateway {
		t.Errorf("rejected token request: error = %v, want an httperr.Error with status %d", err, http.StatusBadGateway)
	}
}

func TestLoaderCredentialValidation(t *testing.T) {
	base := map[string]any{"base_url": "https://x", "vpc_id": "vpc-1"}
	for name, tc := range map[string]struct {
		creds map[string]any
		want  string
	}{
		"id without secret": {
			creds: map[string]any{"client_id": "a", "token_url": "https://i/token"},
			want:  "clientSecret",
		},
		"bad scopes type": {
			creds: map[string]any{"client_id": "a", "client_secret": "b", "token_url": "https://i/token", "scopes": 5},
			want:  "scopes a list or a string",
		},
		"missing token_url": {
			creds: map[string]any{"client_id": "a", "client_secret": "b"},
			want:  "token URL",
		},
		"http token_url": {
			creds: map[string]any{"client_id": "a", "client_secret": "b", "token_url": "http://i/token"},
			want:  "HTTPS",
		},
	} {
		if _, err := Loader(context.Background(), providersConfig(base, tc.creds)); err == nil || err.Code() != http.StatusBadRequest || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: expected 400 containing %q, got %v", name, tc.want, err)
		}
	}

	// Space-separated scopes are accepted.
	if _, err := Loader(context.Background(), providersConfig(base,
		map[string]any{"client_id": "a", "client_secret": "b", "token_url": "https://i/token", "scopes": "x y"})); err != nil {
		t.Errorf("string scopes rejected: %v", err)
	}

	_, err := Loader(context.Background(), providersConfig(base,
		map[string]any{"token": "t", "client_id": "a", "client_secret": "b", "token_url": "https://i/token"}))
	if err == nil || err.Code() != http.StatusBadRequest ||
		!strings.Contains(err.Error(), "provide either 'token' or the OAuth2 client credentials, not both") {
		t.Errorf("expected token/client conflict error, got %v", err)
	}
}

func providersConfig(params, creds map[string]any) providers.Config {
	return providers.Config{Params: params, Creds: creds}
}

func TestLoaderVPCID(t *testing.T) {
	for _, bad := range []string{"", "a/b", ".", "..", "a?b", "a%2fb", "-a", " a", "a b", "a\n", "a\nb"} {
		params := map[string]any{"base_url": "https://x"}
		if bad != "" {
			params["vpc_id"] = bad
		}
		_, err := Loader(context.Background(), providersConfig(params, nil))
		if err == nil || err.Code() != http.StatusBadRequest {
			t.Errorf("vpc_id %q: error = %v, want status %d", bad, err, http.StatusBadRequest)
		}
	}
	if _, err := Loader(context.Background(), providersConfig(map[string]any{"base_url": "https://x", "vpc_id": "vpc-1.a_b"}, nil)); err != nil {
		t.Errorf("valid vpc_id rejected: %v", err)
	}
}

func TestBaseURLPathPrefixPreserved(t *testing.T) {
	var gotPath string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Write([]byte(`{}`))
	}))
	defer api.Close()

	c := NewHTTPClient(api.URL+"/topology", "")
	if _, err := c.GetTopology(context.Background(), "vpc-1", 0, ""); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/topology/v1/topology/vpcs/vpc-1/nodes" {
		t.Errorf("path = %q", gotPath)
	}
}

func TestLoaderRejectsUnusedAuthSettings(t *testing.T) {
	base := map[string]any{"base_url": "https://x", "vpc_id": "vpc-1"}
	const missingClient = "clientId"
	for name, tc := range map[string]struct {
		creds map[string]any
		want  string
	}{
		"token_url without client": {map[string]any{"token_url": "https://i/token"}, missingClient},
		"scopes without client":    {map[string]any{"scopes": []any{"a"}}, "token URL"},
		"token with token_url": {
			map[string]any{"token": "t", "token_url": "https://i/token"},
			"provide either 'token' or the OAuth2 client credentials, not both",
		},
	} {
		_, err := Loader(context.Background(), providersConfig(base, tc.creds))
		if err == nil || err.Code() != http.StatusBadRequest || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want status %d containing %q", name, err, http.StatusBadRequest, tc.want)
		}
	}
}

func TestMissingNodesWarningAndMultiParent(t *testing.T) {
	// A switch listed under two parents keeps the last one.
	sw := []map[string]SwitchAdjacency{
		{"s1": {Switches: []string{"leaf"}}},
		{"s2": {Switches: []string{"leaf"}}},
		{"leaf": {Nodes: []NodeInfo{{NodeID: "n1"}}}},
	}
	want := map[string]struct{}{"n1": {}, "missing": {}}

	var buf bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(&buf)
	defer klog.LogToStderr(true)
	warnMissingNodes(sw, want)
	klog.Flush()
	if out := buf.String(); !strings.Contains(out, "no topology for 1 of 2 requested nodes") || !strings.Contains(out, "missing") {
		t.Errorf("missing-node warning not logged: %q", out)
	}

	topo := buildClusterTopology(sw, want)
	if topo.Len() != 1 {
		t.Fatalf("Len = %d, want 1", topo.Len())
	}
	inst := topo.Instances[0]
	if inst.InstanceID != "n1" {
		t.Errorf("InstanceID = %q, want n1", inst.InstanceID)
	}
	var tiers []string
	for _, ft := range inst.FabricTiers {
		tiers = append(tiers, ft.ID)
	}
	if !reflect.DeepEqual(tiers, []string{"leaf", "s2"}) {
		t.Errorf("FabricTiers = %v, want [leaf s2]", tiers)
	}
}

func TestTokenFailureSurfacesAsBadGateway(t *testing.T) {
	failing := func(context.Context) (string, *httperr.Error) {
		return "", httperr.NewError(http.StatusBadGateway, "OAuth2 token acquisition failed")
	}
	c := NewHTTPClientWithTokenSource("http://127.0.0.1:1", failing)
	_, err := c.GetTopology(context.Background(), "vpc-1", 0, "")
	if err == nil || !strings.Contains(err.Error(), "token acquisition failed") {
		t.Fatalf("expected token acquisition error, got %v", err)
	}
	var herr *httperr.Error
	if !errors.As(err, &herr) || herr.Code() != http.StatusBadGateway {
		t.Errorf("error = %v, want an httperr.Error with status %d", err, http.StatusBadGateway)
	}
}

// TestTokenSourceCancellation checks that cancelling the caller's context ends a
// call that is waiting for a token: GetTopology returns promptly, the token
// source runs once, and no request reaches the API.
func TestTokenSourceCancellation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()

	var calls atomic.Int32
	waiting := make(chan struct{})
	tokenFn := func(ctx context.Context) (string, *httperr.Error) {
		calls.Add(1)
		close(waiting)
		<-ctx.Done() // hold until the caller's cancellation reaches the token source
		return "", httperr.NewError(http.StatusBadGateway, "OAuth2 token request canceled")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := NewHTTPClientWithTokenSource(srv.URL, tokenFn).GetTopology(ctx, "vpc-1", 0, "")
		done <- err
	}()

	<-waiting // the token source is blocked; now cancel the caller's context
	cancel()

	select {
	case err := <-done:
		var herr *httperr.Error
		if !errors.As(err, &herr) || herr.Code() != http.StatusBadGateway {
			t.Errorf("error = %v, want an httperr.Error with status %d", err, http.StatusBadGateway)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetTopology did not return promptly after context cancellation")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("token source called %d times, want 1", n)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("API received %d requests, want 0", n)
	}
}

func TestLoaderBaseURLValidation(t *testing.T) {
	for _, bad := range []string{"", "topology.example.com", "ftp://x", "https://"} {
		_, err := Loader(context.Background(), providersConfig(map[string]any{"base_url": bad, "vpc_id": "vpc-1"}, nil))
		if err == nil || err.Code() != http.StatusBadRequest {
			t.Errorf("base_url %q: error = %v, want status %d", bad, err, http.StatusBadRequest)
		}
	}

	// Plain http is fine without credentials (in-cluster, Envoy supplies auth)...
	if _, err := Loader(context.Background(), providersConfig(map[string]any{"base_url": "http://topology.svc:8080", "vpc_id": "vpc-1"}, nil)); err != nil {
		t.Errorf("http without credentials rejected: %v", err)
	}
	// ...but never with a token or OAuth client credentials.
	for name, creds := range map[string]map[string]any{
		"token": {"token": "t"},
		"oauth": {"client_id": "a", "client_secret": "b", "token_url": "https://i/token"},
	} {
		_, err := Loader(context.Background(), providersConfig(map[string]any{"base_url": "http://topology.svc:8080", "vpc_id": "vpc-1"}, creds))
		if err == nil || err.Code() != http.StatusBadRequest {
			t.Errorf("http with %s credentials: error = %v, want status %d", name, err, http.StatusBadRequest)
		}
	}
}

// TestLoaderRequiresHTTPSWithCredentials checks that credentials are never sent
// over plain http, loopback hosts included.
func TestLoaderRequiresHTTPSWithCredentials(t *testing.T) {
	for name, creds := range map[string]map[string]any{
		"token": {"token": "t"},
		"oauth": {"client_id": "a", "client_secret": "b", "token_url": "https://i/token"},
	} {
		for _, base := range []string{"http://127.0.0.1:9999", "http://localhost:9999", "http://[::1]:9999"} {
			_, err := Loader(context.Background(), providersConfig(map[string]any{"base_url": base, "vpc_id": "vpc-1"}, creds))
			if err == nil || err.Code() != http.StatusBadRequest || !strings.Contains(err.Error(), "must use https") {
				t.Errorf("%s with %s: error = %v, want 400 'must use https'", name, base, err)
			}
		}
	}
}

// TestTokenFailureStatusIsAlways502 checks that a token endpoint's own status
// never reaches the caller as if the DSX API had returned it.
func TestTokenFailureStatusIsAlways502(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusForbidden, http.StatusTooManyRequests} {
		code := code
		failing := func(context.Context) (string, *httperr.Error) {
			return "", httperr.NewError(code, "OAuth2 token acquisition failed")
		}
		_, err := NewHTTPClientWithTokenSource("https://127.0.0.1:1", failing).GetTopology(context.Background(), "vpc-1", 0, "")
		var herr *httperr.Error
		if !errors.As(err, &herr) || herr.Code() != http.StatusBadGateway {
			t.Errorf("token status %d: error = %v, want status %d", code, err, http.StatusBadGateway)
		}
	}
}

// TestTokenSourceIsolatedBetweenGenerations checks that every client from the
// provider's factory (one per topology generation) requests its own token, while
// the pages of one client share one. The IdP issues a token without expires_in,
// which a source caches for its whole lifetime, so a source shared between
// generations would never request another.
func TestTokenSourceIsolatedBetweenGenerations(t *testing.T) {
	var tokenCalls atomic.Int32
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := tokenCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-` + strconv.Itoa(int(n)) + `","token_type":"bearer"}`))
	}))
	defer idp.Close()

	var mu sync.Mutex
	var auths []string
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"switches":[]}`))
	}))
	defer api.Close()

	oldClient, oldAPI := oauthHTTPClient, apiHTTPClient
	oauthHTTPClient, apiHTTPClient = idp.Client(), api.Client()
	defer func() { oauthHTTPClient, apiHTTPClient = oldClient, oldAPI }()

	p, herr := Loader(context.Background(), providersConfig(
		map[string]any{"base_url": api.URL, "vpc_id": "vpc-1"},
		map[string]any{"client_id": "id", "client_secret": "secret", "token_url": idp.URL + "/token"}))
	if herr != nil {
		t.Fatal(herr)
	}
	prov := p.(*Provider)

	for generation := 1; generation <= 2; generation++ {
		c, err := prov.clientFactory()
		if err != nil {
			t.Fatal(err)
		}
		for page := 0; page < 2; page++ {
			if _, err := c.GetTopology(context.Background(), prov.vpcID, 0, ""); err != nil {
				t.Fatal(err)
			}
		}
		if got := int(tokenCalls.Load()); got != generation {
			t.Fatalf("after generation %d: token endpoint called %d times, want %d (one per generation)", generation, got, generation)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"Bearer tok-1", "Bearer tok-1", "Bearer tok-2", "Bearer tok-2"}
	if !reflect.DeepEqual(auths, want) {
		t.Errorf("Authorization headers = %v, want %v", auths, want)
	}
}

// TestStaticTokenIsTrimmed checks that whitespace around a static token, such
// as the newline at the end of a mounted secret file, is not sent in the header.
func TestStaticTokenIsTrimmed(t *testing.T) {
	var (
		mu      sync.Mutex
		gotAuth string
	)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.Write([]byte(`{"switches":[]}`))
	}))
	defer api.Close()
	oldAPI := apiHTTPClient
	apiHTTPClient = api.Client()
	defer func() { apiHTTPClient = oldAPI }()

	p, herr := Loader(context.Background(), providersConfig(
		map[string]any{"base_url": api.URL, "vpc_id": "vpc-1"},
		map[string]any{"token": "abc\n"}))
	if herr != nil {
		t.Fatal(herr)
	}
	prov := p.(*Provider)
	c, _ := prov.clientFactory()
	if _, err := c.GetTopology(context.Background(), prov.vpcID, 0, ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotAuth != "Bearer abc" {
		t.Errorf("auth header = %q, want %q", gotAuth, "Bearer abc")
	}
}
