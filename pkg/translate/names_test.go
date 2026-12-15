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

// blocksWithTwoHosts builds node-01 in accelerator domain nvl-a and the given host in the given domain and sub-domain, as a provider does.
func blocksWithTwoHosts(domain, subDomain, host string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-01", XclrDomainID: "nvl-a"})
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-02", XclrDomainID: domain, XclrSubDomainID: subDomain})
	return cluster.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i-01": "node-01", "i-02": host},
	}}, 0, false)
}

// blockWithTwoHosts builds node-01 and the given host in accelerator domain nvl-a, as a provider does.
func blockWithTwoHosts(host string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-01", XclrDomainID: "nvl-a"})
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-02", XclrDomainID: "nvl-a"})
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

// treeWithTwoHosts builds node-01 under leaf-a and the given host under hostLeaf, both below spine-1, as a provider does.
func treeWithTwoHosts(hostLeaf, host string) *topology.Graph {
	cluster := topology.NewClusterTopology()
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-01", FabricTiers: []topology.FabricTier{{ID: "leaf-a"}, {ID: "spine-1"}}})
	cluster.Append(&topology.InstanceTopology{InstanceID: "i-02", FabricTiers: []topology.FabricTier{{ID: hostLeaf}, {ID: "spine-1"}}})
	return cluster.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i-01": "node-01", "i-02": host},
	}}, 0, false)
}

func TestTreeOutputDropsUnsafeSwitches(t *testing.T) {
	tree := &Config{Plugin: topology.TopologyTree}
	partition := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyTree, Nodes: []string{"node-01", "node-02"}},
	}}
	namedLeaf := func(id, name string) *topology.Graph {
		graph := treeWithTwoLeaves("leaf-a", id)
		graph.Tiers.Vertices["spine-1"].Vertices[id].Name = name
		return graph
	}

	testCases := []struct {
		name         string
		graph        *topology.Graph
		cfg          *Config
		skeletonOnly bool
		dynamicNodes bool
		droppedText  string
		nodeSpec     string
	}{
		{name: "switch ID with a comma", graph: treeWithTwoLeaves("leaf-a", "leaf,07"), cfg: tree, droppedText: "leaf,07"},
		{name: "switch name with a space", graph: namedLeaf("7f3c", "Leaf Switch 07"), cfg: tree, droppedText: "Leaf Switch 07"},
		{name: "named switch ID with a newline", graph: namedLeaf("7f3c\nSwitchName=spine-9 Nodes=node-01", "leaf-07"), cfg: tree, droppedText: "spine-9"},
		{name: "colon in a switch ID with node specs", graph: treeWithTwoLeaves("leaf-a", "leaf:07"), cfg: tree, dynamicNodes: true, droppedText: "leaf:07"},
		{name: "colon in a skeleton switch ID with node specs", graph: treeWithTwoLeaves("leaf-a", "leaf:07"), cfg: tree, skeletonOnly: true, dynamicNodes: true, droppedText: "leaf:07"},
		{name: "partition switch ID with a space", graph: treeWithTwoLeaves("leaf-a", "S 2"), cfg: partition, droppedText: "S 2", nodeSpec: "topo1:spine-1:leaf-a"},
		{name: "colon in a partition switch ID with node specs", graph: treeWithTwoLeaves("leaf-a", "leaf:07"), cfg: partition, dynamicNodes: true, droppedText: "leaf:07", nodeSpec: "topo1:spine-1:leaf-a"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			topologies, httpErr := nt.GenerateTopologyConfig(buf, tc.skeletonOnly, tc.dynamicNodes)
			require.Nil(t, httpErr)
			require.NotContains(t, buf.String(), tc.droppedText)
			require.NotContains(t, buf.String(), "node-02")

			nodeSpec := tc.nodeSpec
			if nodeSpec == "" {
				nodeSpec = "default:spine-1:leaf-a"
			}
			spec, httpErr := nt.GetNodeTopologySpec("node-01", topologies)
			require.Nil(t, httpErr)
			require.Equal(t, nodeSpec, spec)
			spec, httpErr = nt.GetNodeTopologySpec("node-02", topologies)
			require.Nil(t, httpErr)
			require.Empty(t, spec)
		})
	}
}

func TestTreeOutputFailsWhenEveryNodeIsSkipped(t *testing.T) {
	namedSpine := treeWithLeaf("leaf-07", "", "node-01")
	namedSpine.Tiers.Vertices["spine-1"].Name = "Spine 1"

	testCases := []struct {
		name         string
		graph        *topology.Graph
		skeletonOnly bool
	}{
		{name: "every switch dropped", graph: namedSpine, skeletonOnly: true},
		{name: "every node name skipped", graph: treeWithLeaf("leaf-07", "", "node 01")},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, &Config{Plugin: topology.TopologyTree})
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			_, httpErr := nt.GenerateTopologyConfig(buf, tc.skeletonOnly, false)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusBadRequest, httpErr.Code())
			require.Contains(t, httpErr.Error(), "every node was skipped")
			require.Empty(t, buf.String())
		})
	}
}

func TestTreePartitionFallsBackToFlatWhenEverySwitchIsDropped(t *testing.T) {
	cfg := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyTree, Nodes: []string{"node-02"}},
	}}
	nt, err := NewNetworkTopology(treeWithTwoLeaves("leaf-07", "leaf,08"), cfg)
	require.NoError(t, err)
	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Contains(t, buf.String(), "flat: true")
	require.NotContains(t, buf.String(), "leaf,08")
}

func TestTreeOutputHandlesMismatchedKeys(t *testing.T) {
	// rekey stores a child under a key that differs from its ID.
	rekey := func(parent *topology.Vertex, from, to string) {
		parent.Vertices[to] = parent.Vertices[from]
		delete(parent.Vertices, from)
	}
	missingSwitch := treeWithTwoLeaves("leaf-a", "leaf-b")
	rekey(missingSwitch.Tiers.Vertices["spine-1"], "leaf-b", "leaf-b-rekeyed")
	nodeBelowDroppedSwitch := treeWithLeaf("leaf,b", "", "node-01")
	rekey(nodeBelowDroppedSwitch.Tiers.Vertices["spine-1"].Vertices["leaf,b"], "i-01", "i-01-rekeyed")
	keyCycle := treeWithLeaf("leaf-a", "", "node-01")
	rekey(keyCycle.Tiers.Vertices["spine-1"].Vertices["leaf-a"], "i-01", "spine-1")

	testCases := []struct {
		name    string
		graph   *topology.Graph
		code    int
		errText string
		written string
	}{
		{name: "missing switch is reported", graph: missingSwitch, code: http.StatusBadGateway, errText: "missing vertex"},
		{name: "only node below a dropped switch is skipped", graph: nodeBelowDroppedSwitch, code: http.StatusBadRequest, errText: "every node was skipped"},
		{name: "child key naming a switch above it does not loop", graph: keyCycle, written: "SwitchName=leaf-a Nodes=node-01"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, &Config{Plugin: topology.TopologyTree})
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
			if tc.code != 0 {
				require.NotNil(t, httpErr)
				require.Equal(t, tc.code, httpErr.Code())
				require.Contains(t, httpErr.Error(), tc.errText)
				return
			}
			require.Nil(t, httpErr)
			require.Contains(t, buf.String(), tc.written)
		})
	}
}

func TestBlockOutputDropsBlocksWithUnsafeNames(t *testing.T) {
	block := &Config{Plugin: topology.TopologyBlock}
	copyNodeName := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: &BlockNameConfig{NodeNameRegexp: `^(.*)$`, Format: `${1}`},
	}
	copyNodeNamePartition := func(host string) *Config {
		return &Config{Topologies: map[string]*TopologySpec{
			"topo1": {
				Plugin:    topology.TopologyBlock,
				Nodes:     []string{"node-01", host},
				BlockName: &BlockNameConfig{NodeNameRegexp: `^(.*)$`, Format: `${1}`},
			},
		}}
	}

	testCases := []struct {
		name         string
		graph        *topology.Graph
		cfg          *Config
		dynamicNodes bool
		droppedText  string
		droppedNode  string
		nodeSpec     string
	}{
		{name: "accelerator domain with a newline", graph: blocksWithTwoHosts("nvl\nBlockName=x", "", "node-02"), cfg: block,
			droppedText: "BlockName=x", droppedNode: "node-02", nodeSpec: "default:block002"},
		{name: "colon in a block name with node specs", graph: blocksWithTwoHosts("nvl-b", "", "node:02"), cfg: copyNodeName, dynamicNodes: true,
			droppedText: "node:02", droppedNode: "node:02", nodeSpec: "default:node-01"},
		{name: "colon in a partition block name with node specs", graph: blocksWithTwoHosts("nvl-b", "", "node:02"), cfg: copyNodeNamePartition("node:02"), dynamicNodes: true,
			droppedText: "node:02", droppedNode: "node:02", nodeSpec: "topo1:node-01"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			topologies, httpErr := nt.GenerateTopologyConfig(buf, false, tc.dynamicNodes)
			require.Nil(t, httpErr)
			require.Contains(t, buf.String(), "node-01")
			require.NotContains(t, buf.String(), tc.droppedText)

			spec, httpErr := nt.GetNodeTopologySpec("node-01", topologies)
			require.Nil(t, httpErr)
			require.Equal(t, tc.nodeSpec, spec)
			spec, httpErr = nt.GetNodeTopologySpec(tc.droppedNode, topologies)
			require.Nil(t, httpErr)
			require.Empty(t, spec)
		})
	}
}

func TestBlockOutputSkipsUnsafeNodeNames(t *testing.T) {
	testCases := []struct {
		name     string
		cfg      *Config
		nodeSpec string
	}{
		{name: "cluster-wide block", cfg: &Config{Plugin: topology.TopologyBlock}, nodeSpec: "default:block001"},
		{name: "block partition", cfg: &Config{Topologies: map[string]*TopologySpec{
			"topo1": {Plugin: topology.TopologyBlock, Nodes: []string{"node-01", "node 02"}},
		}}, nodeSpec: "topo1:block1"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(blockWithTwoHosts("node 02"), tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			topologies, httpErr := nt.GenerateTopologyConfig(buf, false, true)
			require.Nil(t, httpErr)
			require.Contains(t, buf.String(), "node-01")
			require.NotContains(t, buf.String(), "node 02")

			spec, httpErr := nt.GetNodeTopologySpec("node-01", topologies)
			require.Nil(t, httpErr)
			require.Equal(t, tc.nodeSpec, spec)
			spec, httpErr = nt.GetNodeTopologySpec("node 02", topologies)
			require.Nil(t, httpErr)
			require.Empty(t, spec)
		})
	}
}

func TestTreeOutputSkipsUnsafeNodeNames(t *testing.T) {
	treePartition := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyTree, Nodes: []string{"node-01", "node 02"}},
	}}

	testCases := []struct {
		name     string
		hostLeaf string
		cfg      *Config
		output   string
		nodeSpec string
	}{
		{name: "cluster-wide tree", hostLeaf: "leaf-a", cfg: &Config{Plugin: topology.TopologyTree},
			output: "SwitchName=leaf-a Nodes=node-01\n", nodeSpec: "default:spine-1:leaf-a"},
		{name: "cluster-wide tree, leaf left with no nodes", hostLeaf: "leaf-b", cfg: &Config{Plugin: topology.TopologyTree},
			output: "SwitchName=leaf-b\n", nodeSpec: "default:spine-1:leaf-a"},
		{name: "tree partition", hostLeaf: "leaf-a", cfg: treePartition,
			output: "nodes: node-01", nodeSpec: "topo1:spine-1:leaf-a"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(treeWithTwoHosts(tc.hostLeaf, "node 02"), tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			topologies, httpErr := nt.GenerateTopologyConfig(buf, false, true)
			require.Nil(t, httpErr)
			require.Contains(t, buf.String(), tc.output)
			require.NotContains(t, buf.String(), "node 02")

			spec, httpErr := nt.GetNodeTopologySpec("node-01", topologies)
			require.Nil(t, httpErr)
			require.Equal(t, tc.nodeSpec, spec)
			spec, httpErr = nt.GetNodeTopologySpec("node 02", topologies)
			require.Nil(t, httpErr)
			require.Empty(t, spec)
		})
	}
}

func TestBlockOutputFailsWhenEveryBlockIsDropped(t *testing.T) {
	nt, err := NewNetworkTopology(blockWithHost("nvl-a", "", "node,01"), &Config{Plugin: topology.TopologyBlock})
	require.NoError(t, err)
	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code())
	require.Contains(t, httpErr.Error(), "all blocks were dropped")
	require.Empty(t, buf.String())
}

func TestBlockPartitionFallsBackToFlatWhenEveryBlockIsDropped(t *testing.T) {
	cfg := &Config{Topologies: map[string]*TopologySpec{
		"topo1": {Plugin: topology.TopologyBlock, Nodes: []string{"node 01"}},
	}}
	nt, err := NewNetworkTopology(blockWithHost("nvl-a", "", "node 01"), cfg)
	require.NoError(t, err)
	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Contains(t, buf.String(), "flat: true")
	require.NotContains(t, buf.String(), "node 01")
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

func TestConfOutputKeepsSafeNames(t *testing.T) {
	tree := &Config{Plugin: topology.TopologyTree}
	block := &Config{Plugin: topology.TopologyBlock}

	testCases := []struct {
		name  string
		graph *topology.Graph
		cfg   *Config
		out   string
	}{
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
	copyNodeName := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: &BlockNameConfig{NodeNameRegexp: `^(.*)$`, Format: `${1}`},
	}
	copyNodeNamePartition := func(node string) *Config {
		return &Config{Topologies: map[string]*TopologySpec{
			"topo1": {
				Plugin:    topology.TopologyBlock,
				Nodes:     []string{node},
				BlockName: &BlockNameConfig{NodeNameRegexp: `^(.*)$`, Format: `${1}`},
			},
		}}
	}

	testCases := []struct {
		name         string
		graph        *topology.Graph
		cfg          *Config
		skeletonOnly bool
		written      string
	}{
		{name: "unsafe leaf switch ID in skeleton output", graph: treeWithLeaf("leaf 07", "", "node-01"), cfg: tree, skeletonOnly: true, written: "SwitchName=spine-1\n"},
		{name: "colon in a switch ID without node specs", graph: treeWithLeaf("leaf:07", "", "node-01"), cfg: tree, written: "SwitchName=leaf:07 Nodes=node-01"},
		{name: "colon in a block name without node specs", graph: blockWithHost("nvl-a", "", "node:01"), cfg: copyNodeName, written: "BlockName=node:01 Nodes=node:01"},
		{name: "colon in a partition block name without node specs", graph: blockWithHost("nvl-a", "", "node:01"), cfg: copyNodeNamePartition("node:01"), written: "block: node:01"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			nt, err := NewNetworkTopology(tc.graph, tc.cfg)
			require.NoError(t, err)
			buf := &bytes.Buffer{}
			_, httpErr := nt.GenerateTopologyConfig(buf, tc.skeletonOnly, false)
			require.Nil(t, httpErr)
			require.Contains(t, buf.String(), tc.written)
		})
	}
}
