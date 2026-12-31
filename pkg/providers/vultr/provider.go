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

// Package vultr discovers logical fabric and NVLink locality from the proposed
// Vultr DGXC GPU fabric topology API.
package vultr

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mitchellh/mapstructure"

	"github.com/dsx-ai-factory/topograph/internal/httpauth"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// NAME is the registered provider name.
const NAME = "vultr"

const (
	topologyPath    = "/v2/gpu-fabric/topology/nodes"
	defaultPageSize = 100
)

// Provider reads account-wide inventory using a Vultr API key. The endpoint
// implements the proposed DGXC contract; it is not a general Vultr inventory API.
type Provider struct {
	apiKey    string
	endpoint  *url.URL
	client    *http.Client
	trimTiers int
	backoff   func(*http.Response, int) time.Duration
}

// NamedLoader registers the Vultr provider.
func NamedLoader() (string, providers.Loader) { return NAME, Loader }

// Loader validates configuration without contacting the API.
func Loader(_ context.Context, cfg providers.Config) (providers.Provider, *httperr.Error) {
	return newProvider(cfg, &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
}

func newProvider(cfg providers.Config, client *http.Client) (*Provider, *httperr.Error) {
	params := struct {
		ServerURL string `mapstructure:"serverURL"`
		TrimTiers int    `mapstructure:"trimTiers"`
	}{}
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{Result: &params, ErrorUnused: true})
	if err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, "invalid Vultr parameter decoder")
	}
	if err := decoder.Decode(cfg.Params); err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, "invalid Vultr parameters (expected serverURL and trimTiers)")
	}
	apiKey, ok := cfg.Creds["apiKey"].(string)
	if !ok {
		return nil, httperr.NewError(http.StatusBadRequest, "Vultr apiKey is required and must be a string")
	}
	apiKey = strings.TrimSpace(apiKey)
	if httpauth.ValidateBearerToken(apiKey, "Bearer") != nil || strings.Contains(apiKey, " ") {
		return nil, httperr.NewError(http.StatusBadRequest, "Vultr apiKey is required and must be a nonempty token")
	}
	endpoint, err := url.Parse(params.ServerURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return nil, httperr.NewError(http.StatusBadRequest, "serverURL is required and must be an absolute HTTPS URL without credentials, query, or fragment")
	}
	if params.TrimTiers < 0 {
		return nil, httperr.NewError(http.StatusBadRequest, "trimTiers must be nonnegative")
	}
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	return &Provider{apiKey: apiKey, endpoint: endpoint.JoinPath(topologyPath), client: client, trimTiers: params.TrimTiers}, nil
}

// GenerateTopologyConfig maps requested instance UUIDs to logical switch groups.
// No graph is returned unless every page and topology invariant validates.
func (p *Provider) GenerateTopologyConfig(ctx context.Context, pageSize *int, instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {
	requested := make(map[string]bool)
	nodes := make(map[string]bool)
	for _, ci := range instances {
		for id, node := range ci.Instances {
			if !validID(id) || !validID(node) || id == topology.NoTopology || requested[id] || nodes[node] {
				return nil, httperr.NewError(http.StatusBadRequest, "instance IDs and node names must be nonempty and unique")
			}
			requested[id], nodes[node] = true, true
		}
	}
	cluster := topology.NewClusterTopology()
	if len(requested) == 0 {
		return cluster.ToGraph(NAME, instances, p.trimTiers, false), nil
	}
	size := defaultPageSize
	if pageSize != nil {
		if *pageSize <= 0 {
			return nil, httperr.NewError(http.StatusBadRequest, "pageSize must be positive")
		}
		size = *pageSize
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	inventory, err := p.fetchAll(ctx, size)
	if err != nil {
		return nil, err
	}
	normalized, err := normalize(inventory)
	if err != nil {
		return nil, err
	}
	for _, inst := range normalized {
		if !requested[inst.InstanceID] {
			continue
		}
		delete(requested, inst.InstanceID)
		// A known node with no fabric or accelerator locality belongs under
		// no-topology; retain domain-only records independently of fabric.
		if len(inst.FabricTiers) != 0 || inst.XclrDomainID != "" {
			cluster.Append(inst)
		}
	}
	if len(requested) != 0 {
		return nil, httperr.NewError(http.StatusBadGateway, fmt.Sprintf("Vultr inventory is missing %d requested node(s)", len(requested)))
	}
	return cluster.ToGraph(NAME, instances, p.trimTiers, false), nil
}
