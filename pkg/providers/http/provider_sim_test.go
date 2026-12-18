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
	nethttp "net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const simModel = `switches:
  root:
    switches: [leaf1, leaf2]
blocks:
  - switch: leaf1
    nodes: [n1, n2]
    labels:
      topology.kubernetes.io/region: r1
      hardware: gpu
    annotations:
      accelerator.topology.test/domain: nvl1
  - switch: leaf2
    nodes: [n3]
    labels:
      topology.kubernetes.io/region: r1
`

func writeSimFile(t *testing.T, data string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "model.yaml")
	require.NoError(t, os.WriteFile(name, []byte(data), 0600))
	return name
}

func loadSim(t *testing.T, params map[string]any) providers.Provider {
	t.Helper()
	p, err := LoaderSim(context.Background(), providers.Config{Params: params})
	require.Nil(t, err)
	return p
}

func TestSimLoaderValidation(t *testing.T) {
	name, _ := NamedLoaderSim()
	require.Equal(t, "http-sim", name)

	model := writeSimFile(t, simModel)
	for _, tc := range []struct {
		params map[string]any
		want   string
	}{
		{nil, "'modelFileName' is required"},
		{map[string]any{"modelFileName": ""}, "'modelFileName' is required"},
		{map[string]any{"modelFileName": filepath.Join(t.TempDir(), "missing.yaml")}, "failed to load model file"},
		{map[string]any{"modelFileName": writeSimFile(t, "bad: yaml: input:")}, "failed to load model file"},
		{map[string]any{"modelFileName": model, "trimTiers": -1}, "'trimTiers' must be nonnegative"},
		{map[string]any{"modelFileName": model, "api_error": 2}, "'api_error' must be 0, 1, or an HTTP status from 400 to 599"},
		{map[string]any{"modelFileName": model, "api_error": 600}, "'api_error' must be 0, 1, or an HTTP status from 400 to 599"},
		{map[string]any{"modelFileName": model, "missingNodes": "skip"}, `'missingNodes' must be "error" or "warn"`},
		{map[string]any{"modelFileName": model, "request": map[string]any{"url": "https://example.invalid"}}, "invalid http-sim parameters"},
	} {
		_, err := LoaderSim(context.Background(), providers.Config{Params: tc.params})
		require.NotNil(t, err, "%v", tc.params)
		require.Equal(t, nethttp.StatusBadRequest, err.Code(), "%v", tc.params)
		require.Contains(t, err.Error(), tc.want, "%v", tc.params)
	}
}

func TestSimModelTopology(t *testing.T) {
	model := writeSimFile(t, simModel)
	for trim, want := range [][]string{{"leaf1", "root"}, {"leaf1"}, {}} {
		p := loadSim(t, map[string]any{"modelFileName": model, "trimTiers": trim})
		cis, err := p.(*simProvider).GetComputeInstances(context.Background())
		require.Nil(t, err)
		g, err := p.GenerateTopologyConfig(context.Background(), nil, cis)
		require.Nil(t, err)
		require.Equal(t, want, g.Instances["n1"].NetworkLayers, "trim %d", trim)
		require.Equal(t, "gpu", g.Instances["n1"].Labels["hardware"])
		require.Len(t, g.Domains, 1)
		require.Len(t, g.Domains["nvl1"], 2)
	}

	p := loadSim(t, map[string]any{"modelFileName": model})
	g, err := p.GenerateTopologyConfig(context.Background(), nil, instances("r1", "n1", "node-1", "n2", "node-2", "n3", "node-3"))
	require.Nil(t, err)
	require.ElementsMatch(t, []string{"node-1", "node-2"}, leafNodes(t, g, "root", "leaf1"))
	require.ElementsMatch(t, []string{"node-3"}, leafNodes(t, g, "root", "leaf2"))
}

func TestSimMissingNodes(t *testing.T) {
	model := writeSimFile(t, simModel)
	cis := instances("r1", "n1", "n1", "ghost", "ghost")

	_, err := loadSim(t, map[string]any{"modelFileName": model}).GenerateTopologyConfig(context.Background(), nil, cis)
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusBadGateway, err.Code())
	require.Contains(t, err.Error(), "1 requested node(s) have no topology record: ghost")

	g, err := loadSim(t, map[string]any{"modelFileName": model, "missingNodes": "warn"}).GenerateTopologyConfig(context.Background(), nil, cis)
	require.Nil(t, err)
	require.Equal(t, []string{"n1"}, leafNodes(t, g, "root", "leaf1"))
	require.Equal(t, []string{"ghost"}, leafNodes(t, g, topology.NoTopology))
}

func TestSimRegionMismatch(t *testing.T) {
	p := loadSim(t, map[string]any{"modelFileName": writeSimFile(t, simModel)})
	_, err := p.GenerateTopologyConfig(context.Background(), nil, instances("r2", "n1", "n1"))
	require.NotNil(t, err)
	require.Equal(t, nethttp.StatusBadGateway, err.Code())
	require.Contains(t, err.Error(), `instance "n1": response region "r1" does not match requested region "r2"`)
}

func TestSimAPIError(t *testing.T) {
	model := writeSimFile(t, simModel)
	for _, tc := range []struct {
		apiErr int
		code   int
		msg    string
	}{
		{errTopology, nethttp.StatusBadGateway, "topology endpoint: API error"},
		{nethttp.StatusTooManyRequests, nethttp.StatusTooManyRequests, "topology endpoint: HTTP request failed"},
	} {
		p := loadSim(t, map[string]any{"modelFileName": model, "api_error": tc.apiErr})
		g, err := p.GenerateTopologyConfig(context.Background(), nil, instances("r1", "n1", "n1"))
		require.Nil(t, g)
		require.NotNil(t, err)
		require.Equal(t, tc.code, err.Code())
		require.Contains(t, err.Error(), tc.msg)

		// An empty request never reaches the endpoint, so api_error does not apply.
		g, err = p.GenerateTopologyConfig(context.Background(), nil, nil)
		require.Nil(t, err)
		require.NotNil(t, g)
	}
}
