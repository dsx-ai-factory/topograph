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

package vultr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

func ptr[T any](v T) *T { return &v }

func toyNodes() []node {
	result := []node{}
	for i, id := range []string{"A", "B", "C", "D"} {
		leaves, domain := []string{"L1", "L2"}, "nvl-1"
		if i == 2 {
			domain = "nvl-2"
		}
		if i == 3 {
			leaves, domain = []string{"L3", "L4"}, "nvl-3"
		}
		result = append(result, node{
			ID: id, Fabric: &fabric{Tiers: []tier{{1, leaves}, {2, []string{"S1", "S2", "S3", "S4"}}}},
			ScaleUp: &scaleUpDomain{ptr(true), ptr("nvlink"), ptr(domain)},
		})
	}
	return result
}

func requested(ids ...string) []topology.ComputeInstances {
	instances := map[string]string{}
	for _, id := range ids {
		instances[id] = "worker-" + id
	}
	return []topology.ComputeInstances{{Instances: instances}}
}

func serve(t *testing.T, handler http.HandlerFunc) *Provider {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	loaded, err := Loader(context.Background(), providers.Config{Creds: map[string]any{"apiKey": "fake-vultr-api-key"}, Params: map[string]any{"serverURL": server.URL}})
	require.Nil(t, err)
	p := loaded.(*Provider)
	p.client.Transport = server.Client().Transport
	p.backoff = func(*http.Response, int) time.Duration { return 0 }
	return p
}

func writePage(t *testing.T, w http.ResponseWriter, nodes []node, next string) {
	t.Helper()
	page := inventoryPage{Nodes: nodes}
	page.Meta.Links.Next = &next
	require.NoError(t, json.NewEncoder(w).Encode(page))
}

func TestToyTopologyPagination(t *testing.T) {
	for _, nextForm := range []string{"cursor", "relative", "absolute", "query"} {
		t.Run(nextForm, func(t *testing.T) {
			calls := 0
			var endpoint string
			p := serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				require.Equal(t, "GET", r.Method)
				require.Equal(t, topologyPath, r.URL.Path)
				require.Equal(t, "application/json", r.Header.Get("Accept"))
				require.Equal(t, "Bearer fake-vultr-api-key", r.Header.Get("Authorization"))
				require.Empty(t, r.Header.Get("Cookie"))
				require.Equal(t, "2", r.URL.Query().Get("per_page"))
				if calls == 1 {
					require.Empty(t, r.URL.Query().Get("cursor"))
					next := "page+2="
					switch nextForm {
					case "relative":
						next = topologyPath + "?cursor=page%2B2%3D&per_page=2"
					case "absolute":
						next = endpoint + "?cursor=page%2B2%3D&per_page=2"
					case "query":
						next = "?cursor=page%2B2%3D"
					}
					writePage(t, w, toyNodes()[:2], next)
				} else {
					require.Equal(t, "page+2=", r.URL.Query().Get("cursor"))
					writePage(t, w, toyNodes()[2:], "")
				}
			})
			endpoint = p.endpoint.String()
			graph, err := p.GenerateTopologyConfig(context.Background(), ptr(2), requested("A", "B", "C", "D"))
			require.Nil(t, err)
			require.Equal(t, 2, calls)
			require.Len(t, graph.Tiers.Vertices, 1)
			for _, spine := range graph.Tiers.Vertices {
				require.Len(t, spine.Vertices, 2)
				sizes := []int{}
				for _, su := range spine.Vertices {
					sizes = append(sizes, len(su.Vertices))
				}
				slices.Sort(sizes)
				require.Equal(t, []int{1, 3}, sizes)
			}
			require.Len(t, graph.Domains, 3)
			a, b, c, d := graph.Instances["A"], graph.Instances["B"], graph.Instances["C"], graph.Instances["D"]
			require.Equal(t, a.NetworkLayers, b.NetworkLayers)
			require.Equal(t, a.NetworkLayers, c.NetworkLayers)
			require.NotEqual(t, a.NetworkLayers[0], d.NetworkLayers[0])
			require.Equal(t, a.NetworkLayers[1], d.NetworkLayers[1])
			require.Equal(t, "nvl-1", a.Labels[topology.KeyTopologyXclrDomain])
			require.Equal(t, "nvl-2", c.Labels[topology.KeyTopologyXclrDomain])
		})
	}
}

func TestStableGroups(t *testing.T) {
	first, err := normalize(toyNodes())
	require.Nil(t, err)
	inventory := toyNodes()
	slices.Reverse(inventory)
	for _, n := range inventory {
		for _, tier := range n.Fabric.Tiers {
			slices.Reverse(tier.SwitchIDs)
		}
	}
	reversed, err := normalize(inventory)
	require.Nil(t, err)
	for i, n := range first {
		require.Equal(t, n, reversed[len(first)-i-1])
	}
	subset, err := normalize(inventory[:1])
	require.Nil(t, err)
	require.Equal(t, reversed[0], subset[0])
	// Length-prefixing through JSON avoids concatenation collisions.
	require.NotEqual(t, groupID(1, []string{"a,b", "c"}), groupID(1, []string{"a", "b,c"}))
	require.NotEqual(t, groupID(1, []string{"a"}), groupID(2, []string{"a"}))
	require.LessOrEqual(t, len(first[0].FabricTiers[0].ID), 63)
}

func TestInvalidInventory(t *testing.T) {
	cases := map[string]func([]node) []node{
		"duplicate node":      func(n []node) []node { return append(n, n[0]) },
		"missing identity":    func(n []node) []node { n[0].ID = ""; return n },
		"partial overlap":     func(n []node) []node { n[3].Fabric.Tiers[0].SwitchIDs = []string{"L2", "L3"}; return n },
		"different parent":    func(n []node) []node { n[1].Fabric.Tiers[1].SwitchIDs = []string{"other"}; return n },
		"missing parent":      func(n []node) []node { n[1].Fabric.Tiers = n[1].Fabric.Tiers[:1]; return n },
		"empty tiers":         func(n []node) []node { n[0].Fabric.Tiers = nil; return n },
		"empty set":           func(n []node) []node { n[0].Fabric.Tiers[0].SwitchIDs = nil; return n },
		"empty switch":        func(n []node) []node { n[0].Fabric.Tiers[0].SwitchIDs[0] = " "; return n },
		"duplicate switch":    func(n []node) []node { n[0].Fabric.Tiers[0].SwitchIDs = []string{"L1", "L1"}; return n },
		"tier starts at zero": func(n []node) []node { n[0].Fabric.Tiers[0].Tier = 0; return n },
		"tier gap":            func(n []node) []node { n[0].Fabric.Tiers[1].Tier = 3; return n },
		"absent scale up":     func(n []node) []node { n[0].ScaleUp = nil; return n },
		"absent supported":    func(n []node) []node { n[0].ScaleUp.Supported = nil; return n },
		"absent domain":       func(n []node) []node { n[0].ScaleUp.DomainID = nil; return n },
		"empty domain":        func(n []node) []node { n[0].ScaleUp.DomainID = ptr(""); return n },
		"unknown technology":  func(n []node) []node { n[0].ScaleUp.Type = ptr("other"); return n },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			result, err := normalize(mutate(toyNodes()))
			require.Nil(t, result)
			require.NotNil(t, err)
			require.Equal(t, http.StatusBadGateway, err.Code())
		})
	}
}

func TestUnsupportedDomain(t *testing.T) {
	inventory := toyNodes()[:1]
	inventory[0].ScaleUp.Supported = ptr(false)
	inventory[0].ScaleUp.Type = ptr("other")
	result, err := normalize(inventory)
	require.Nil(t, err)
	require.Empty(t, result[0].XclrDomainID)
	require.Len(t, result[0].FabricTiers, 2)
}

func TestMissingAndNullTopology(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			inventory := toyNodes()
			inventory[0].Fabric = nil
			inventory[0].ScaleUp = &scaleUpDomain{Supported: ptr(false)}
			inventory[1].Fabric = nil                                    // domain only
			inventory[2].ScaleUp = &scaleUpDomain{Supported: ptr(false)} // fabric only
			p := serve(t, func(w http.ResponseWriter, r *http.Request) { writePage(t, w, inventory, "") })
			ids := []string{"A", "B", "C"}
			if missing {
				ids = append(ids, "missing")
			}
			g, err := p.GenerateTopologyConfig(context.Background(), nil, requested(ids...))
			if missing {
				require.Nil(t, g)
				require.Equal(t, 502, err.Code())
				return
			}
			require.Nil(t, err)
			require.Contains(t, g.Tiers.Vertices[topology.NoTopology].Vertices, "A")
			require.Empty(t, g.Instances["B"].NetworkLayers)
			require.Equal(t, "nvl-1", g.Instances["B"].Labels[topology.KeyTopologyXclrDomain])
			require.Len(t, g.Instances["C"].NetworkLayers, 2)
			require.Empty(t, g.Instances["C"].Labels)
			require.NotContains(t, g.Instances, "D")
		})
	}
}

func TestTrimAndArbitraryDepth(t *testing.T) {
	p := serve(t, func(w http.ResponseWriter, r *http.Request) {
		nodes := toyNodes()
		for i := range nodes {
			nodes[i].Fabric.Tiers = append(nodes[i].Fabric.Tiers, tier{3, []string{"core"}})
		}
		writePage(t, w, nodes, "")
	})
	for _, trim := range []int{0, 1, 3, 10} {
		p.trimTiers = trim
		g, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Nil(t, err)
		require.Len(t, g.Instances["A"].NetworkLayers, max(0, 3-trim))
		require.Equal(t, "nvl-1", g.Instances["A"].Labels[topology.KeyTopologyXclrDomain])
	}
}

func TestLoader(t *testing.T) {
	name, loader := NamedLoader()
	require.Equal(t, "vultr", name)
	_, err := loader(context.Background(), providers.Config{})
	require.NotNil(t, err)
	require.Equal(t, 400, err.Code())
	for _, base := range []string{"https://example.com", "https://example.com/", "https://example.com/proxy/"} {
		p, err := loader(context.Background(), providers.Config{Creds: map[string]any{"apiKey": "fake-vultr-api-key"}, Params: map[string]any{"serverURL": base}})
		require.Nil(t, err)
		require.Equal(t, strings.TrimRight(base, "/")+topologyPath, p.(*Provider).endpoint.String())
	}
	for _, params := range []map[string]any{
		{"serverURL": "http://example.com"}, {"serverURL": "/nodes"},
		{"serverURL": "https://example.com?x=1"}, {"serverURL": "https://example.com?"},
		{"serverURL": "https://user@example.com"}, {"serverURL": "https://example.com/#fragment"},
		{"serverURL": ""}, {"trimTiers": -1}, {"trimTiers": "bad"}, {"unknown": true},
	} {
		if _, ok := params["serverURL"]; !ok {
			params["serverURL"] = "https://example.com"
		}
		_, err := loader(context.Background(), providers.Config{Creds: map[string]any{"apiKey": "fake-vultr-api-key"}, Params: params})
		require.NotNil(t, err, "%v", params)
		require.Equal(t, 400, err.Code())
	}
	_, err = loader(context.Background(), providers.Config{
		Params: map[string]any{"serverURL": "https://example.com"},
		Creds:  map[string]any{"apiKey": "fake-explicit-api-key"},
	})
	require.Nil(t, err)
}

func TestRequestValidationAndEmpty(t *testing.T) {
	calls := 0
	p := serve(t, func(w http.ResponseWriter, r *http.Request) { calls++ })
	g, err := p.GenerateTopologyConfig(context.Background(), nil, nil)
	require.Nil(t, err)
	require.Empty(t, g.Tiers.Vertices)
	for _, input := range [][]topology.ComputeInstances{
		{{Instances: map[string]string{"": "worker"}}},
		{{Instances: map[string]string{"A": ""}}},
		{{Instances: map[string]string{"A": "same", "B": "same"}}},
		{{Instances: map[string]string{"A": "one"}}, {Instances: map[string]string{"A": "two"}}},
		{{Instances: map[string]string{topology.NoTopology: "worker"}}},
	} {
		g, err := p.GenerateTopologyConfig(context.Background(), nil, input)
		require.Nil(t, g)
		require.Equal(t, 400, err.Code())
	}
	_, err = p.GenerateTopologyConfig(context.Background(), ptr(0), requested("A"))
	require.Equal(t, 400, err.Code())
	require.Zero(t, calls)
}

func TestPaginationFailures(t *testing.T) {
	for _, next := range []string{
		"https://elsewhere.example/nodes?cursor=next", "http://example.com/nodes?cursor=next",
		"/wrong?cursor=next", "?cursor=", "?cursor=one&cursor=two", "?cursor=next#fragment",
		"https://user@example.com/nodes?cursor=next", "?cursor=%zz", "https://%xx",
	} {
		t.Run(next, func(t *testing.T) {
			calls := 0
			p := serve(t, func(w http.ResponseWriter, r *http.Request) { calls++; writePage(t, w, toyNodes(), next) })
			g, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
			require.Nil(t, g)
			require.Equal(t, 502, err.Code())
			require.Equal(t, 1, calls)
		})
	}
	t.Run("cycle", func(t *testing.T) {
		calls := 0
		p := serve(t, func(w http.ResponseWriter, r *http.Request) { calls++; writePage(t, w, []node{}, "same") })
		_, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Equal(t, 502, err.Code())
		require.Equal(t, 2, calls)
	})
	t.Run("page limit", func(t *testing.T) {
		calls := 0
		p := serve(t, func(w http.ResponseWriter, r *http.Request) { calls++; writePage(t, w, []node{}, fmt.Sprint(calls)) })
		_, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Equal(t, 502, err.Code())
		require.Equal(t, maxPages, calls)
	})
	t.Run("duplicates across pages", func(t *testing.T) {
		calls := 0
		p := serve(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			next := ""
			if calls == 1 {
				next = "second"
			}
			writePage(t, w, toyNodes(), next)
		})
		_, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Equal(t, 502, err.Code())
	})
}

func TestUpstreamFailures(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			p := serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				require.Equal(t, "Bearer fake-vultr-api-key", r.Header.Get("Authorization"))
				w.WriteHeader(status)
				_, _ = w.Write([]byte("private upstream details"))
			})
			g, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
			require.Nil(t, g)
			require.Equal(t, status, err.Code())
			require.NotContains(t, err.Error(), "private upstream details")
			expected := 1
			if status >= 429 {
				expected = 5
			}
			require.Equal(t, expected, calls)
		})
	}
	for _, body := range []string{"not-json", `{}`, `{"nodes":null}`, `{"nodes":{}}`, `{"nodes":[{"node_id":1}]}`, `{"nodes":[]} trailing`} {
		p := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
		g, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Nil(t, g)
		require.Equal(t, 502, err.Code())
	}
	t.Run("redirect", func(t *testing.T) {
		calls := 0
		p := serve(t, func(w http.ResponseWriter, r *http.Request) { calls++; http.Redirect(w, r, "/other", http.StatusFound) })
		_, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Equal(t, 502, err.Code())
		require.Equal(t, 1, calls)
	})
	t.Run("oversized response", func(t *testing.T) {
		calls := 0
		p := serve(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			_, _ = w.Write([]byte(strings.Repeat(" ", (32<<20)+1)))
		})
		_, err := p.GenerateTopologyConfig(context.Background(), nil, requested("A"))
		require.Equal(t, 502, err.Code())
		require.Equal(t, 1, calls)
	})
	for _, canceled := range []bool{true, false} {
		p := serve(t, func(w http.ResponseWriter, r *http.Request) { writePage(t, w, toyNodes(), "") })
		ctx, cancel := context.WithCancel(context.Background())
		code := 408
		if !canceled {
			ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			code = 504
		}
		cancel()
		_, err := p.GenerateTopologyConfig(ctx, nil, requested("A"))
		require.Equal(t, code, err.Code())
	}
}

func TestAPIKeyCredentials(t *testing.T) {
	for _, tc := range []struct {
		name  string
		creds map[string]any
		want  string
	}{
		{"explicit", map[string]any{"apiKey": "fake-explicit-key"}, "fake-explicit-key"},
		{"trim whitespace", map[string]any{"apiKey": " fake-explicit-key\n"}, "fake-explicit-key"},
		{"missing", nil, ""},
		{"empty", map[string]any{"apiKey": ""}, ""},
		{"wrong type", map[string]any{"apiKey": 123}, ""},
		{"invalid token", map[string]any{"apiKey": "fake\r\nkey"}, ""},
		{"control byte", map[string]any{"apiKey": "fake\x00key"}, ""},
		{"delete byte", map[string]any{"apiKey": "fake\x7fkey"}, ""},
		{"embedded space", map[string]any{"apiKey": "fake key"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Loader(context.Background(), providers.Config{Params: map[string]any{"serverURL": "https://example.com"}, Creds: tc.creds})
			if tc.want == "" {
				require.Nil(t, p)
				require.NotNil(t, err)
				require.Equal(t, http.StatusBadRequest, err.Code())
				require.NotContains(t, err.Error(), "fake")
			} else {
				require.Nil(t, err)
				require.Equal(t, tc.want, p.(*Provider).apiKey)
			}
		})
	}
}
