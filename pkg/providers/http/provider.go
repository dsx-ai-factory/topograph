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

// Package http implements the generic HTTP API provider. It reads fabric
// paths and optional accelerator domains from a configurable JSON topology
// endpoint and converts them into the canonical topology graph.
package http

import (
	"context"
	nethttp "net/http"
	"time"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const NAME = "http"

type Provider struct {
	cfg     *config
	client  *nethttp.Client
	newAuth func() authenticator
	// backoff overrides the shared retry backoff; nil keeps the default.
	backoff func(resp *nethttp.Response, attempt int) time.Duration
}

func NamedLoader() (string, providers.Loader) {
	return NAME, Loader
}

func Loader(_ context.Context, cfg providers.Config) (providers.Provider, *httperr.Error) {
	return newProvider(cfg, newHTTPClient())
}

// newHTTPClient returns a client with verified TLS that never follows redirects,
// so credentials are only sent to the configured hosts. Clients share the
// default transport and its connection pool across provider loads. The timeout
// bounds one request, including reading its body, so token and login requests
// are limited even before the provider settings are parsed.
func newHTTPClient() *nethttp.Client {
	return &nethttp.Client{
		Timeout:   defaultAttemptTimeout,
		Transport: nethttp.DefaultTransport,
		CheckRedirect: func(*nethttp.Request, []*nethttp.Request) error {
			return nethttp.ErrUseLastResponse
		},
	}
}

func newProvider(cfg providers.Config, client *nethttp.Client) (*Provider, *httperr.Error) {
	creds, err := credentialsFromConfig(cfg.Creds)
	if err != nil {
		return nil, err
	}
	var params Params
	if err := decodeStrict(cfg.Params, &params); err != nil {
		return nil, badRequest("invalid http provider parameters: %v", err)
	}
	authHeader, newAuth, err := parseAuth(params.Auth, creds, client)
	if err != nil {
		return nil, err
	}
	c, err := parseConfig(&params, authHeader)
	if err != nil {
		return nil, err
	}
	// Topology requests use the configured per-attempt limit, so a stalled
	// upstream is retried instead of consuming the whole deadline.
	topologyClient := *client
	topologyClient.Timeout = c.attemptTimeout
	return &Provider{cfg: c, client: &topologyClient, newAuth: newAuth}, nil
}

func (p *Provider) GenerateTopologyConfig(ctx context.Context, pageSize *int, instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {
	requested, err := newRequestedSet(instances)
	if err != nil {
		return nil, err
	}
	cluster := topology.NewClusterTopology()
	if len(requested) == 0 {
		return cluster.ToGraph(NAME, instances, p.cfg.trimTiers, false), nil
	}

	size := defaultPageSize
	if pageSize != nil && *pageSize > 0 {
		size = *pageSize
	}

	// One deadline covers token acquisition, pagination, and retries.
	ctx, cancel := context.WithTimeout(ctx, p.cfg.timeout)
	defer cancel()

	records, err := p.fetchAll(ctx, p.newAuth(), size)
	if err != nil {
		return nil, err
	}
	if err := requested.match(records, cluster, p.cfg.missingNodes); err != nil {
		return nil, err
	}
	return cluster.ToGraph(NAME, instances, p.cfg.trimTiers, false), nil
}
