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

package akamai

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/validation"

	graphengine "github.com/dsx-ai-factory/topograph/pkg/engines/graph"
	"github.com/dsx-ai-factory/topograph/pkg/engines/slurm"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

func fakeCredentials() map[string]any {
	return map[string]any{"token": "fake-test-token"}
}

func fixture(t *testing.T) TopologyResult {
	t.Helper()
	data, err := os.ReadFile("../../../tests/output/akamai/topology.json")
	require.NoError(t, err)
	var result TopologyResult
	require.NoError(t, json.Unmarshal(data, &result))
	return result
}

func requestedFixture(snapshot TopologyResult) []topology.ComputeInstances {
	instances := map[string]string{}
	for _, sw := range snapshot.Data {
		for _, host := range sw.Hosts {
			if _, exists := instances[host.UUID]; !exists {
				instances[host.UUID] = "worker" + strconv.Itoa(len(instances)+1)
			}
		}
	}
	instances["missing"] = "worker4"
	return []topology.ComputeInstances{{Region: snapshot.Region, Instances: instances}}
}

func TestLoader(t *testing.T) {
	name, loader := NamedLoader()
	require.Equal(t, "akamai", name)
	_, err := loader(context.Background(), providers.Config{Creds: fakeCredentials()})
	require.NotNil(t, err)
	require.Contains(t, err.Error(), "apiUrl is required")
	for _, params := range []map[string]any{
		{"apiUrl": "http://example.invalid"}, {"apiUrl": "relative"}, {"apiUrl": "ftp://example.invalid"}, {"apiUrl": "https://user:fake@example.invalid"},
		{"apiUrl": "https://example.invalid?secret=fake"}, {"apiUrl": "https://example.invalid#fragment"},
		{"apiUrl": "%"}, {"apiUrl": 123}, {"trimTiers": 3}, {"trimTiers": "invalid"},
	} {
		_, err := loader(context.Background(), providers.Config{Params: params, Creds: fakeCredentials()})
		require.NotNil(t, err, "%v", params)
		require.Equal(t, http.StatusBadRequest, err.Code())
	}
	for _, creds := range []map[string]any{nil, {}, {"token": nil}, {"token": 123}, {"token": ""}, {"token": " "}, {"token": "fake\r\nheader"}, {"token": "fake\ttoken"}, {"token": "fake\x00token"}, {"token": "fake\x7ftoken"}, {"clientId": "fake", "clientSecret": "fake"}} {
		_, err := loader(context.Background(), providers.Config{Params: map[string]any{"apiUrl": "https://example.invalid"}, Creds: creds})
		require.NotNil(t, err)
		require.Equal(t, http.StatusBadRequest, err.Code())
		require.Contains(t, err.Error(), "creds.token")
	}
}

func TestAuthenticatedPagination(t *testing.T) {
	snapshot := fixture(t)
	pages := len(snapshot.Data)
	var pageCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "application/json", r.Header.Get("Accept"))
		assert.Equal(t, "/api/topology", r.URL.Path)
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "Bearer fake-test-token", r.Header.Get("Authorization"))
		assert.Equal(t, "fake1", r.URL.Query().Get("region"))
		if !assert.Equal(t, []string{"gpu_fabric"}, r.URL.Query()["fabric"]) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, "25", r.URL.Query().Get("page_size"))
		pageCalls.Add(1)
		page, parseErr := strconv.Atoi(r.URL.Query().Get("page"))
		if !assert.NoError(t, parseErr) || page < 1 || page > pages {
			w.WriteHeader(400)
			return
		}
		// Switches and their parents appear on different pages.
		assert.NoError(t, json.NewEncoder(w).Encode(TopologyResult{Region: snapshot.Region, Page: page, Pages: pages, Results: pages, Data: snapshot.Data[page-1 : page]}))
	}))
	defer server.Close()
	p, err := Loader(context.Background(), providers.Config{Creds: fakeCredentials(), Params: map[string]any{"apiUrl": server.URL + "/api/"}})
	require.Nil(t, err)
	size := minPageSize
	requested := requestedFixture(snapshot)
	graphs := make(chan *topology.Graph, 4)
	generate := func() {
		g, err := p.GenerateTopologyConfig(context.Background(), &size, requested)
		assert.Nil(t, err)
		graphs <- g
	}
	generate()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(generate)
	}
	wg.Wait()
	for range 4 {
		assertFixtureGraph(t, <-graphs)
	}
	require.EqualValues(t, 4*pages, pageCalls.Load())
}

func assertFixtureGraph(t *testing.T, g *topology.Graph) {
	t.Helper()
	require.NotNil(t, g)
	// The GPU fabric has one spine, and r07a.gtor01 sorts first and serves all three hosts.
	require.Len(t, g.Tiers.Vertices, 2)
	gspine := g.Tiers.Vertices[switchID("fake1", "r01.gspine01.fake1.fab")]
	require.NotNil(t, gspine)
	require.Len(t, gspine.Vertices, 1)
	require.Len(t, gspine.Vertices[switchID("fake1", "r07a.gtor01.fake1.gpu")].Vertices, 3, "multiple ports must not duplicate hosts")
	require.Equal(t, "worker4", g.Tiers.Vertices[topology.NoTopology].Vertices["missing"].Name)
	require.Nil(t, g.Domains, "GPU fabric does not imply accelerator domains")
	require.Len(t, g.Instances, 4)
	require.Empty(t, g.Instances["missing"].NetworkLayers)
	for id, instance := range g.Instances {
		if id == "missing" {
			continue
		}
		require.Equal(t, []string{"r07a.gtor01.fake1.gpu", "r01.gspine01.fake1.fab"}, instance.NetworkLayers)
	}
}

func simpleRecords() []Switch {
	return []Switch{{Name: "leaf", Uplinks: []Link{{Device: "root"}}, Hosts: []Host{{UUID: "n1"}}}, {Name: "root", Uplinks: []Link{}, Hosts: []Host{}}}
}

func testProvider(records []Switch, region string) *Provider {
	return &Provider{client: &simClient{regions: map[string][]Switch{region: records}}}
}

func TestMultipleParentsAndTrim(t *testing.T) {
	var records []Switch
	require.NoError(t, json.Unmarshal([]byte(`[
		{"name":"leaf","uplinks":[{"device":"b"},{"device":"a"},{"device":"a"}],"hosts":[{"host_uuid":"n1"}]},
		{"name":"leaf","uplinks":[{"device":"c"}],"hosts":[{"host_uuid":"n1"}]},
		{"name":"a","uplinks":[{"device":"root"}]},
		{"name":"b","uplinks":[{"device":"root"}]},
		{"name":"c","uplinks":[{"device":"root"}]},
		{"name":"root","uplinks":[]}
	]`), &records))
	p := testProvider(records, "r")
	requested := []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "worker"}}}
	g, err := p.GenerateTopologyConfig(context.Background(), nil, requested)
	require.Nil(t, err)
	// The smallest uplink wins: leaf -> a -> root.
	root := g.Tiers.Vertices[switchID("r", "root")]
	require.Len(t, root.Vertices, 1)
	parent := root.Vertices[switchID("r", "a")]
	require.NotNil(t, parent)
	require.Equal(t, "worker", parent.Vertices[switchID("r", "leaf")].Vertices["n1"].Name)
	require.Equal(t, []string{"leaf", "a", "root"}, g.Instances["n1"].NetworkLayers)
	p.params.TrimTiers = 1
	g, err = p.GenerateTopologyConfig(context.Background(), nil, requested)
	require.Nil(t, err)
	require.Len(t, g.Tiers.Vertices, 1)
	require.Equal(t, []string{"leaf", "a"}, g.Instances["n1"].NetworkLayers)
}

func parseRecords(t *testing.T, data string) []Switch {
	t.Helper()
	var records []Switch
	require.NoError(t, json.Unmarshal([]byte(data), &records))
	return records
}

func TestRedundantFabricMergesToTree(t *testing.T) {
	// Two-tier CLOS: every leaf uplinks to both spines, and every host is
	// dual-homed to a leaf pair. Merging yields one spine over two leaves.
	records := parseRecords(t, `[
		{"name":"leaf1a","uplinks":[{"device":"spine2"},{"device":"spine1"}],"hosts":[{"host_uuid":"n1"},{"host_uuid":"n2"}]},
		{"name":"leaf1b","uplinks":[{"device":"spine1"},{"device":"spine2"}],"hosts":[{"host_uuid":"n1"},{"host_uuid":"n2"}]},
		{"name":"leaf2a","uplinks":[{"device":"spine1"},{"device":"spine2"}],"hosts":[{"host_uuid":"n3"}]},
		{"name":"leaf2b","uplinks":[{"device":"spine1"},{"device":"spine2"}],"hosts":[{"host_uuid":"n3"}]},
		{"name":"spine1","uplinks":[]},
		{"name":"spine2","uplinks":[]}
	]`)
	requested := []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "w1", "n2": "w2", "n3": "w3"}}}
	g, err := testProvider(records, "r").GenerateTopologyConfig(context.Background(), nil, requested)
	require.Nil(t, err)
	require.Len(t, g.Tiers.Vertices, 1)
	for _, spine := range g.Tiers.Vertices {
		require.Len(t, spine.Vertices, 2)
		hosts := 0
		for _, leaf := range spine.Vertices {
			hosts += len(leaf.Vertices)
		}
		require.Equal(t, 3, hosts)
	}
	require.Equal(t, g.Instances["n1"].NetworkLayers, g.Instances["n2"].NetworkLayers)
	require.NotEqual(t, g.Instances["n1"].NetworkLayers[0], g.Instances["n3"].NetworkLayers[0])
	require.Equal(t, g.Instances["n1"].NetworkLayers[1], g.Instances["n3"].NetworkLayers[1])
	_, err = slurm.GenerateOutput(context.Background(), g, nil)
	require.Nil(t, err)
}

func TestUnmergeableAttachmentsResolveToFirstParent(t *testing.T) {
	// a and b serve different host sets, so they cannot merge; n1 is
	// placed once, under the first switch in name order.
	records := parseRecords(t, `[
		{"name":"b","uplinks":[{"device":"root"}],"hosts":[{"host_uuid":"n1"},{"host_uuid":"n2"}]},
		{"name":"a","uplinks":[{"device":"root"}],"hosts":[{"host_uuid":"n1"}]},
		{"name":"root","uplinks":[]}
	]`)
	requested := []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "w1", "n2": "w2"}}}
	g, err := testProvider(records, "r").GenerateTopologyConfig(context.Background(), nil, requested)
	require.Nil(t, err)
	root := g.Tiers.Vertices[switchID("r", "root")]
	require.Len(t, root.Vertices, 2)
	require.Contains(t, root.Vertices[switchID("r", "a")].Vertices, "n1")
	require.Equal(t, []string{"n2"}, slices.Collect(maps.Keys(root.Vertices[switchID("r", "b")].Vertices)))
	require.Equal(t, []string{"a", "root"}, g.Instances["n1"].NetworkLayers)
	require.Equal(t, []string{"b", "root"}, g.Instances["n2"].NetworkLayers)
}

func TestInconsistentHeightsSkipMerge(t *testing.T) {
	// n2 attaches directly to the spine, so the spine is one hop from n2 and
	// two from n1. Merger cannot layer this; each host still gets one path.
	records := parseRecords(t, `[
		{"name":"leaf","uplinks":[{"device":"spine"}],"hosts":[{"host_uuid":"n1"}]},
		{"name":"spine","uplinks":[],"hosts":[{"host_uuid":"n2"}]}
	]`)
	requested := []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "w1", "n2": "w2"}}}
	g, err := testProvider(records, "r").GenerateTopologyConfig(context.Background(), nil, requested)
	require.Nil(t, err)
	require.Equal(t, []string{"leaf", "spine"}, g.Instances["n1"].NetworkLayers)
	require.Equal(t, []string{"spine"}, g.Instances["n2"].NetworkLayers)
}

func TestDiscoveryFailures(t *testing.T) {
	for _, tt := range []struct {
		name    string
		records []Switch
		message string
	}{
		{"cycle", []Switch{{Name: "leaf", Uplinks: []Link{{Device: "root"}}, Hosts: []Host{{UUID: "n1"}}}, {Name: "root", Uplinks: []Link{{Device: "leaf"}}}}, "cycle"},
		{"dangling", []Switch{{Name: "leaf", Uplinks: []Link{{Device: "absent"}}, Hosts: []Host{{UUID: "n1"}}}}, "unknown switch"},
		{"no name", []Switch{{Hosts: []Host{{UUID: "n1"}}}}, "no name"},
		{"empty parent", []Switch{{Name: "leaf", Uplinks: []Link{{}}, Hosts: []Host{{UUID: "n1"}}}}, "empty uplink"},
		{"empty host", []Switch{{Name: "leaf", Hosts: []Host{{}}}}, "empty host"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, err := testProvider(tt.records, "r").GenerateTopologyConfig(context.Background(), nil, []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "worker"}}})
			require.Nil(t, g)
			require.NotNil(t, err)
			require.Equal(t, 502, err.Code())
			require.ErrorContains(t, err, tt.message)
		})
	}
}

func TestRegionIsolationAndEncoding(t *testing.T) {
	regions := []string{"region +/&=", "second"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		region := r.URL.Query().Get("region")
		assert.Contains(t, regions, region)
		assert.Equal(t, "gpu_fabric", r.URL.Query().Get("fabric"))
		id := "n1"
		if region == "second" {
			id = "n2"
		}
		records := simpleRecords()
		records[0].Hosts = []Host{{UUID: id}}
		assert.NoError(t, json.NewEncoder(w).Encode(TopologyResult{Region: region, Data: records, Page: 1, Pages: 1, Results: 2}))
	}))
	defer server.Close()
	p, err := Loader(context.Background(), providers.Config{Creds: fakeCredentials(), Params: map[string]any{"apiUrl": server.URL}})
	require.Nil(t, err)
	g, err := p.GenerateTopologyConfig(context.Background(), nil, []topology.ComputeInstances{
		{Region: regions[0], Instances: map[string]string{"n1": "worker1"}}, {Region: regions[1], Instances: map[string]string{"n2": "worker2"}},
	})
	require.Nil(t, err)
	require.Len(t, g.Tiers.Vertices, 2, "same switch names in different regions stay separate")
	for _, region := range regions {
		require.NotNil(t, g.Tiers.Vertices[switchID(region, "root")])
		for _, name := range []string{"root", "leaf"} {
			require.Empty(t, validation.IsValidLabelValue(switchID(region, name)))
		}
	}
	output, outputErr := slurm.GenerateOutput(context.Background(), g, nil)
	require.Nil(t, outputErr)
	for _, region := range regions {
		for _, name := range []string{"root", "leaf"} {
			require.Equal(t, 1, strings.Count(string(output), "SwitchName="+switchID(region, name)+" "))
		}
	}
}

func TestRequestValidationAndCancellation(t *testing.T) {
	p := testProvider(simpleRecords(), "r")
	for _, requested := range [][]topology.ComputeInstances{
		{{Instances: map[string]string{"n1": "worker"}}}, {{Region: "r", Instances: map[string]string{"": "worker"}}},
		{{Region: "r", Instances: map[string]string{"n1": "worker"}}, {Region: "other", Instances: map[string]string{"n1": "worker"}}},
		{{Region: "r", Instances: map[string]string{"n1": "worker"}}, {Region: "r", Instances: map[string]string{"n1": "different"}}},
	} {
		_, err := p.GenerateTopologyConfig(context.Background(), nil, requested)
		require.NotNil(t, err)
		require.Equal(t, 400, err.Code())
	}
	for _, size := range []int{0, -1, 24, 101} {
		_, err := p.GenerateTopologyConfig(context.Background(), &size, nil)
		require.Equal(t, 400, err.Code())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.GenerateTopologyConfig(ctx, nil, []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "worker"}}})
	require.NotNil(t, err)
	require.Equal(t, 502, err.Code())
	// Empty requests do not use the client.
	g, err := (&Provider{}).GenerateTopologyConfig(context.Background(), nil, nil)
	require.Nil(t, err)
	require.Empty(t, g.Tiers.Vertices)
}

func TestEngineIntegration(t *testing.T) {
	p := testProvider(simpleRecords(), "r")
	g, err := p.GenerateTopologyConfig(context.Background(), nil, []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "worker"}}})
	require.Nil(t, err)
	output, err := slurm.GenerateOutput(context.Background(), g, nil)
	require.Nil(t, err)
	require.Contains(t, string(output), "SwitchName="+switchID("r", "root")+" Switches="+switchID("r", "leaf"))
	require.Contains(t, string(output), "SwitchName="+switchID("r", "leaf")+" Nodes=worker")
	engine, err := graphengine.Loader(context.Background(), nil)
	require.Nil(t, err)
	output, err = engine.GenerateOutput(context.Background(), g, nil)
	require.Nil(t, err)
	var instances topology.Instances
	require.NoError(t, json.Unmarshal(output, &instances))
	require.Equal(t, []string{"leaf", "root"}, instances.Instances[0].NetworkLayers)
	// The GPU fabric fixture is a single tree, so slurm accepts it.
	snapshot := fixture(t)
	g, err = testProvider(snapshot.Data, snapshot.Region).GenerateTopologyConfig(context.Background(), nil, requestedFixture(snapshot))
	require.Nil(t, err)
	_, err = slurm.GenerateOutput(context.Background(), g, nil)
	require.Nil(t, err)
	output, err = engine.GenerateOutput(context.Background(), g, nil)
	require.Nil(t, err)
	require.NoError(t, json.Unmarshal(output, &instances))
	require.Len(t, instances.Instances, 4)
}

func TestMissingHostsInJSON(t *testing.T) {
	for _, hosts := range []map[string]string{
		{"n1": "worker1", "missing": "worker2"},
		{"missing": "worker2"},
	} {
		g, err := testProvider(simpleRecords(), "r").GenerateTopologyConfig(context.Background(), nil, []topology.ComputeInstances{{Region: "r", Instances: hosts}})
		require.Nil(t, err)
		engine, err := graphengine.Loader(context.Background(), nil)
		require.Nil(t, err)
		output, err := engine.GenerateOutput(context.Background(), g, nil)
		require.Nil(t, err)
		var doc topology.Instances
		require.NoError(t, json.Unmarshal(output, &doc))
		require.Len(t, doc.Instances, len(hosts))
		foundMissing := false
		for _, instance := range doc.Instances {
			if instance.ID == "missing" {
				foundMissing = true
				require.NotNil(t, instance.NetworkLayers)
				require.Empty(t, instance.NetworkLayers)
			}
		}
		require.True(t, foundMissing)
	}
}

func TestDiscoveryDepthLimit(t *testing.T) {
	var records []Switch
	for level := range maxTopologyDepth + 1 {
		sw := Switch{Name: strconv.Itoa(level)}
		if level < maxTopologyDepth {
			sw.Uplinks = []Link{{Device: strconv.Itoa(level + 1)}}
		}
		records = append(records, sw)
	}
	records[0].Hosts = []Host{{UUID: "n1"}}
	g, err := testProvider(records, "r").GenerateTopologyConfig(context.Background(), nil, []topology.ComputeInstances{{Region: "r", Instances: map[string]string{"n1": "worker"}}})
	require.Nil(t, g)
	require.NotNil(t, err)
	require.Equal(t, http.StatusBadGateway, err.Code())
	require.ErrorContains(t, err, "depth limit")
}

func TestLoopbackURLs(t *testing.T) {
	for _, endpoint := range []string{"http://localhost:1234", "http://127.0.0.1:1234", "http://[::1]:1234", "https://example.invalid"} {
		require.NoError(t, validateURL(endpoint))
	}
	for _, endpoint := range []string{"http://example.invalid", "http://192.0.2.1", "http://[2001:db8::1]"} {
		require.ErrorContains(t, validateURL(endpoint), "use HTTPS")
	}
}
