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
	"maps"
	"slices"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/models"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const NAME_SIM = "http-sim"

// errTopology is the api_error value that fails the topology request with HTTP 502.
const errTopology = 1

// simParams adds missingNodes to the shared simulation parameters.
type simParams struct {
	providers.SimulationParams `mapstructure:",squash"`
	MissingNodes               string `mapstructure:"missingNodes"`
}

// simProvider answers from records built from a model, with no network access.
type simProvider struct {
	*providers.BaseSimProvider
	records      []*record
	apiErr       int
	missingNodes string
}

func NamedLoaderSim() (string, providers.Loader) {
	return NAME_SIM, LoaderSim
}

func LoaderSim(_ context.Context, cfg providers.Config) (providers.Provider, *httperr.Error) {
	var params simParams
	if err := decodeStrict(cfg.Params, &params); err != nil {
		return nil, badRequest("invalid http-sim parameters: %v", err)
	}
	if params.ModelFileName == "" {
		return nil, badRequest("'modelFileName' is required")
	}
	if params.TrimTiers < 0 {
		return nil, badRequest("'trimTiers' must be nonnegative")
	}
	if a := params.APIError; a != 0 && a != errTopology && (a < 400 || a > 599) {
		return nil, badRequest("'api_error' must be 0, %d, or an HTTP status from 400 to 599", errTopology)
	}
	missingNodes, err := parseMissingNodes(params.MissingNodes)
	if err != nil {
		return nil, err
	}
	model, loadErr := models.NewModelFromFile(params.ModelFileName)
	if loadErr != nil {
		return nil, badRequest("failed to load model file: %v", loadErr)
	}
	return &simProvider{
		BaseSimProvider: providers.NewBaseSimProvider(model, params.TrimTiers),
		records:         modelRecords(model),
		apiErr:          params.APIError,
		missingNodes:    missingNodes,
	}, nil
}

// modelRecords builds one record per model node, as the parser would from a response.
func modelRecords(model *models.Model) []*record {
	names := slices.Sorted(maps.Keys(model.Nodes))
	records := make([]*record, 0, len(names))
	for i, name := range names {
		node := model.Nodes[name]
		records = append(records, &record{
			identity:          node.ID,
			region:            node.Labels[models.LabelTopologyRegion],
			networkPath:       node.NetLayers,
			acceleratorDomain: node.AcceleratorDomain(),
			item:              i,
		})
	}
	return records
}

// GenerateTopologyConfig runs the http provider's matching on the model records.
func (p *simProvider) GenerateTopologyConfig(_ context.Context, _ *int, instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {
	requested, err := newRequestedSet(instances)
	if err != nil {
		return nil, err
	}
	cluster := topology.NewClusterTopology()
	if len(requested) != 0 {
		switch {
		case p.apiErr == errTopology:
			return nil, badGateway("topology endpoint: %v", providers.ErrAPIError)
		case p.apiErr != 0:
			return nil, httperr.NewError(p.apiErr, "topology endpoint: HTTP request failed")
		}
		if err := requested.match(p.records, cluster, p.missingNodes); err != nil {
			return nil, err
		}
	}
	return p.ToGraph(NAME_SIM, cluster, instances, false), nil
}
