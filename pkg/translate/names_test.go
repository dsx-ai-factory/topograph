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

package translate

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// treeWithLeaf builds one node under a leaf switch and spine-1, as a provider does.
func treeWithLeaf(leafID, leafName, nodeName string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{
		InstanceID:  "i-01",
		FabricTiers: []topology.FabricTier{{ID: leafID, Name: leafName}, {ID: "spine-1"}},
	})
	return cluster.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i-01": nodeName},
	}}, 0, false)
}

// blockWithHost builds one node in an accelerator domain and optional sub-domain, as a provider does.
func blockWithHost(domain, subDomain, host string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-01", XclrDomainID: domain, XclrSubDomainID: subDomain})
	return cluster.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i-01": host},
	}}, 0, false)
}

// blocksWithTwoHosts builds node-01 in accelerator domain nvl-a and the given host in nvl-b, as a provider does.
func blocksWithTwoHosts(host string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-01", XclrDomainID: "nvl-a"})
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-02", XclrDomainID: "nvl-b"})
	return cluster.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i-01": "node-01", "i-02": host},
	}}, 0, false)
}

// treeWithTwoLeaves builds node-01 under leafA and node-02 under leafB, both below spine-1, as a provider does.
func treeWithTwoLeaves(leafA, leafB string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-01", FabricTiers: []topology.FabricTier{{ID: leafA}, {ID: "spine-1"}}})
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-02", FabricTiers: []topology.FabricTier{{ID: leafB}, {ID: "spine-1"}}})
	return cluster.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i-01": "node-01", "i-02": "node-02"},
	}}, 0, false)
}

func TestNewNetworkTopologyRejectsUnsafeNames(t *testing.T) {
	tree := &Config{Plugin: topology.TopologyTree}
	block := &Config{Plugin: topology.TopologyBlock}
	treePartition := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyTree, Nodes: []string{"node 01"}},
	}}
	blockPartition := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyBlock, Nodes: []string{"node 01"}},
	}}

	testCases := []struct {
		name  string
		graph *topology.Graph
		cfg   *Config
		err   string
	}{
		{name: "switch ID with a space", graph: treeWithLeaf("leaf 07", "", "node-01"), cfg: tree, err: `switch ID "leaf 07" contains ' '`},
		{name: "switch ID with a comma", graph: treeWithLeaf("leaf,07", "", "node-01"), cfg: tree, err: `contains ','`},
		{name: "switch ID with a hash", graph: treeWithLeaf("leaf#07", "", "node-01"), cfg: tree, err: `contains '#'`},
		{name: "switch ID with a host range", graph: treeWithLeaf("sw[1-3]", "", "node-01"), cfg: tree, err: `contains '['`},
		{name: "switch ID with a quote", graph: treeWithLeaf(`leaf"07`, "", "node-01"), cfg: tree, err: `contains '"'`},
		{name: "switch ID with a backslash", graph: treeWithLeaf(`leaf07\`, "", "node-01"), cfg: tree, err: `contains '\\'`},
		{name: "switch ID with a tab", graph: treeWithLeaf("leaf\t07", "", "node-01"), cfg: tree, err: `contains '\t'`},
		{name: "switch ID with a carriage return", graph: treeWithLeaf("leaf\r07", "", "node-01"), cfg: tree, err: `contains '\r'`},
		{name: "switch ID with a vertical tab", graph: treeWithLeaf("leaf\v07", "", "node-01"), cfg: tree, err: `contains '\v'`},
		{name: "switch ID with a form feed", graph: treeWithLeaf("leaf\f07", "", "node-01"), cfg: tree, err: `contains '\f'`},
		{name: "switch ID with a NUL", graph: treeWithLeaf("leaf\x0007", "", "node-01"), cfg: tree, err: `contains '\x00'`},
		{name: "switch name with a space", graph: treeWithLeaf("7f3c", "Leaf Switch 07", "node-01"), cfg: tree, err: `switch name "Leaf Switch 07" (ID "7f3c") contains ' '`},
		{name: "named switch ID with a newline", graph: treeWithLeaf("7f3c\nSwitchName=spine-9 Nodes=node-01", "leaf-07", "node-01"), cfg: tree, err: `contains '\n'`},
		{name: "node name with a space", graph: treeWithLeaf("leaf-07", "", "node 01"), cfg: tree, err: `node name "node 01" contains ' '`},
		{name: "accelerator domain with a newline", graph: blockWithHost("nvl\nBlockName=x", "", "node-01"), cfg: block, err: `contains '\n'`},
		{name: "accelerator sub-domain with a newline", graph: blockWithHost("nvl-a", "rack\ninvalid", "node-01"), cfg: block, err: `domain or sub-domain name "rack\ninvalid" of block "block001" contains '\n'`},
		{name: "node name in a domain with a comma", graph: blockWithHost("nvl-a", "", "node,01"), cfg: block, err: `node name "node,01" in block "block001" contains ','`},
		{name: "node name with a space in a tree partition", graph: treeWithLeaf("leaf-07", "", "node 01"), cfg: treePartition, err: `node name "node 01" contains ' '`},
		{name: "node name with a space in a block partition", graph: blockWithHost("nvl-a", "", "node 01"), cfg: blockPartition, err: `node name "node 01" contains ' '`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			httpErr := nt.Generate(buf)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusBadGateway, httpErr.Code())
			require.Contains(t, httpErr.Error(), tc.err)
			require.Empty(t, buf.String())
		})
	}
}

func TestValidateRejectsUnsafeBlockNameFormat(t *testing.T) {
	cfg := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: &BlockNameConfig{NodeNameRegexp: `^node-(\d+)$`, Format: `rack ${1}`},
	}
	_, err := NewNetworkTopology(blockWithHost("nvl-a", "", "node-01"), cfg)
	require.EqualError(t, err, `blockName.format "rack ${1}" contains ' ', which topology.conf cannot represent`)
}

func TestGenerateTopologyConfigRejectsSpecBlockNameFormat(t *testing.T) {
	cfg := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: &BlockNameConfig{NodeNameRegexp: `^node-(\d+)$`, Format: `rack:${1}`},
	}
	nt, err := NewNetworkTopology(blockWithHost("nvl-a", "", "node-01"), cfg)
	require.NoError(t, err)

	_, httpErr := nt.GenerateTopologyConfig(&bytes.Buffer{}, false, false)
	require.Nil(t, httpErr)

	_, httpErr = nt.GenerateTopologyConfig(&bytes.Buffer{}, false, true)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code())
	require.Equal(t, `blockName.format "rack:${1}" contains ':', which node topology specs cannot represent`, httpErr.Error())
}

func TestTopologyYamlRejectsUnsafeNames(t *testing.T) {
	testCases := []struct {
		name string
		id   string
		err  string
	}{
		{name: "switch ID with a space", id: "S 2", err: `switch ID "S 2" contains ' '`},
		{name: "switch ID with a tab", id: "S\t2", err: `contains '\t'`},
		{name: "switch ID with a newline", id: "S\n2", err: `contains '\n'`},
		{name: "switch ID with a NUL", id: "S\x002", err: `contains '\x00'`},
		{name: "switch ID with a comma", id: "S,2", err: `contains ','`},
		{name: "switch ID with a host range", id: "S[2]", err: `contains '['`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				Topologies: map[string]*TopologySpec{
					"topo1": {
						Plugin: topology.TopologyTree,
						Nodes:  []string{"node-01"},
					},
				},
			}
			nt, err := NewNetworkTopology(treeWithLeaf(tc.id, "", "node-01"), cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			httpErr := nt.Generate(buf)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusBadGateway, httpErr.Code())
			require.Contains(t, httpErr.Error(), tc.err)
			require.Empty(t, buf.String())
		})
	}
}

func TestTopologyYamlKeepsSafeNames(t *testing.T) {
	testCases := []struct {
		name    string
		id      string
		written string
	}{
		{name: "hash in a switch ID", id: "S#2", written: "switch: S#2"},
		{name: "quote in a switch ID", id: `S"2`, written: `switch: S"2`},
		{name: "backslash in a switch ID", id: `S\2`, written: `switch: S\2`},
		{name: "carriage return in a switch ID", id: "S\r2", written: `switch: "S\r2"`},
		{name: "vertical tab in a switch ID", id: "S\v2", written: `switch: "S\v2"`},
		{name: "form feed in a switch ID", id: "S\f2", written: `switch: "S\f2"`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				Topologies: map[string]*TopologySpec{
					"topo1": {
						Plugin: topology.TopologyTree,
						Nodes:  []string{"node-01"},
					},
				},
			}
			nt, err := NewNetworkTopology(treeWithLeaf(tc.id, "Leaf Switch", "node-01"), cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			require.Nil(t, nt.Generate(buf))
			require.Contains(t, buf.String(), tc.written)
		})
	}
}

func TestNewNetworkTopologyKeepsSafeNames(t *testing.T) {
	tree := &Config{Plugin: topology.TopologyTree}
	block := &Config{Plugin: topology.TopologyBlock}

	testCases := []struct {
		name  string
		graph *topology.Graph
		cfg   *Config
		out   string
	}{
		{
			name:  "slash in a switch ID",
			graph: treeWithLeaf("sw/rack3", "", "node-01"),
			cfg:   tree,
			out:   "SwitchName=spine-1 Switches=sw/rack3\nSwitchName=sw/rack3 Nodes=node-01\n",
		},
		{
			name:  "space in a comment-only switch ID",
			graph: treeWithLeaf("7f3c 01", "leaf-07", "node-01"),
			cfg:   tree,
			out:   "SwitchName=spine-1 Switches=leaf-07\n# leaf-07=7f3c 01\nSwitchName=leaf-07 Nodes=node-01\n",
		},
		{
			name:  "space in a comment-only domain name",
			graph: blockWithHost("nvl a", "", "node-01"),
			cfg:   block,
			out:   "# block001=nvl a\nBlockName=block001 Nodes=node-01\nBlockSizes=1\n",
		},
		{
			name:  "space and comma in a comment-only sub-domain name",
			graph: blockWithHost("nvl-a", "rack 1,west", "node-01"),
			cfg:   block,
			out:   "# block001=rack 1,west\nBlockName=block001 Nodes=node-01\nBlockSizes=1\n",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			require.Nil(t, nt.Generate(buf))
			require.Equal(t, tc.out, buf.String())
		})
	}
}

func TestGenerateTopologyConfigChecksOnlyWrittenNames(t *testing.T) {
	tree := &Config{Plugin: topology.TopologyTree}
	block := &Config{Plugin: topology.TopologyBlock}
	partition := func(nodes string) *Config {
		return &Config{Topologies: map[string]*TopologySpec{
			"topo1": {Plugin: topology.TopologyTree, Nodes: []string{nodes}},
		}}
	}
	namedSpine := treeWithLeaf("leaf-07", "", "node-01")
	namedSpine.Tiers.Vertices["spine-1"].Name = "Spine 1"
	copyNodeName := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: &BlockNameConfig{NodeNameRegexp: `^(.*)$`, Format: `${1}`},
	}
	keepNodeNumber := &BlockNameConfig{NodeNameRegexp: `^node-([0-9]+)$`, Format: `rack-${1}`}
	dropUnmatched := &Config{Plugin: topology.TopologyBlock, BlockName: keepNodeNumber}
	dropUnmatchedPartition := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyBlock, Nodes: []string{"node-01", "bad host"}, BlockName: keepNodeNumber},
	}}
	copyNodeNamePartition := func(node string) *Config {
		return &Config{Topologies: map[string]*TopologySpec{
			"topo1": {
				Plugin:    topology.TopologyBlock,
				Nodes:     []string{node},
				BlockName: &BlockNameConfig{NodeNameRegexp: `^(.*)$`, Format: `${1}`},
			},
		}}
	}
	flatPartition := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyFlat, Nodes: []string{"node 01"}},
	}}

	testCases := []struct {
		name         string
		graph        *topology.Graph
		cfg          *Config
		skeletonOnly bool
		dynamicNodes bool
		err          string
	}{
		{name: "unsafe switch ID outside the partition", graph: treeWithTwoLeaves("leaf-07", "leaf,08"), cfg: partition("node-01")},
		{name: "unsafe switch ID inside the partition", graph: treeWithTwoLeaves("leaf-07", "leaf,08"), cfg: partition("node-02"), err: `switch ID "leaf,08" contains ','`},
		{name: "unsafe leaf switch ID in skeleton output", graph: treeWithLeaf("leaf 07", "", "node-01"), cfg: tree, skeletonOnly: true},
		{name: "unsafe top-level switch name in skeleton output", graph: namedSpine, cfg: tree, skeletonOnly: true, err: `switch name "Spine 1" (ID "spine-1") contains ' '`},
		{name: "colon in a switch ID without node specs", graph: treeWithLeaf("leaf:07", "", "node-01"), cfg: tree},
		{name: "colon in a switch ID with node specs", graph: treeWithLeaf("leaf:07", "", "node-01"), cfg: tree, dynamicNodes: true, err: `switch ID "leaf:07" in node topology specs contains ':'`},
		{name: "colon in a skeleton switch ID with node specs", graph: treeWithLeaf("leaf:07", "", "node-01"), cfg: tree, skeletonOnly: true, dynamicNodes: true, err: `contains ':'`},
		{name: "colon in a partition switch ID with node specs", graph: treeWithLeaf("leaf:07", "", "node-01"), cfg: partition("node-01"), dynamicNodes: true, err: `contains ':'`},
		{name: "unsafe node name in skeleton block output", graph: blockWithHost("nvl-a", "", "node 01"), cfg: block, skeletonOnly: true},
		{name: "unsafe node name copied into a skeleton block name", graph: blockWithHost("nvl-a", "", "node 01"), cfg: copyNodeName, skeletonOnly: true, err: `block name "node 01" contains ' '`},
		{name: "unsafe node name in a skeleton partition", graph: treeWithLeaf("leaf-07", "", "node 01"), cfg: partition("node 01"), skeletonOnly: true},
		{name: "unsafe node name in a dropped block", graph: blocksWithTwoHosts("bad host"), cfg: dropUnmatched},
		{name: "unsafe node name in a dropped partition block", graph: blocksWithTwoHosts("bad host"), cfg: dropUnmatchedPartition},
		{name: "colon in a block name without node specs", graph: blockWithHost("nvl-a", "", "node:01"), cfg: copyNodeName},
		{name: "colon in a block name with node specs", graph: blockWithHost("nvl-a", "", "node:01"), cfg: copyNodeName, dynamicNodes: true, err: `block name "node:01" in node topology specs contains ':'`},
		{name: "colon in a partition block name without node specs", graph: blockWithHost("nvl-a", "", "node:01"), cfg: copyNodeNamePartition("node:01")},
		{name: "colon in a partition block name with node specs", graph: blockWithHost("nvl-a", "", "node:01"), cfg: copyNodeNamePartition("node:01"), dynamicNodes: true, err: `block name "node:01" in node topology specs contains ':'`},
		{name: "unsafe node name in a flat partition", graph: treeWithLeaf("leaf-07", "", "node 01"), cfg: flatPartition},
		{name: "unsafe node name copied into a skeleton partition block name", graph: blockWithHost("nvl-a", "", "node 01"), cfg: copyNodeNamePartition("node 01"), skeletonOnly: true, err: `block name "node 01" contains ' '`},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			_, httpErr := nt.GenerateTopologyConfig(buf, tc.skeletonOnly, tc.dynamicNodes)
			if tc.err == "" {
				require.Nil(t, httpErr)
				return
			}
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusBadGateway, httpErr.Code())
			require.Contains(t, httpErr.Error(), tc.err)
			require.Empty(t, buf.String())
		})
	}
}
