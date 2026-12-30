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
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// TestToTreeTopologySkeletonOnly verifies that skeleton-only output for a
// "topology/tree" config keeps only the top-level (root) switches, declared
// by name alone: intermediate and leaf switches are omitted entirely, and the
// top-level switch's own Switches= list is dropped too, since either would
// change (and so trigger a reconfigure) whenever a switch is added or removed
// below the top level.
func TestToTreeTopologySkeletonOnly(t *testing.T) {
	v, _ := GetTreeTestSet(false)
	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, true, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=S1\n", buf.String())
}

// TestToTreeTopologySkeletonOnlyMultipleTopLevelSwitches verifies that
// skeleton-only output declares every sibling top-level switch by name alone,
// each independently of the others' descendants.
func TestToTreeTopologySkeletonOnlyMultipleTopLevelSwitches(t *testing.T) {
	nA1 := &topology.Vertex{ID: "IA1", Name: "NodeA1"}
	swA := &topology.Vertex{ID: "SA", Vertices: map[string]*topology.Vertex{"IA1": nA1}}

	nB1 := &topology.Vertex{ID: "IB1", Name: "NodeB1"}
	swB2 := &topology.Vertex{ID: "SB2", Vertices: map[string]*topology.Vertex{"IB1": nB1}}
	swB := &topology.Vertex{ID: "SB", Vertices: map[string]*topology.Vertex{"SB2": swB2}}

	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{"SA": swA, "SB": swB}}

	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, true, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=SA\nSwitchName=SB\n", buf.String())
}

// TestToTreeTopologySkeletonOnlyLeafTopLevel verifies that a top-level switch
// whose only children are compute nodes (no intermediate switch tier below
// it) still gets declared under skeleton-only, instead of being silently
// dropped because it has neither a Switches= nor a (skeleton-suppressed)
// Nodes= line to emit.
func TestToTreeTopologySkeletonOnlyLeafTopLevel(t *testing.T) {
	n1 := &topology.Vertex{ID: "I1", Name: "Node001"}
	n2 := &topology.Vertex{ID: "I2", Name: "Node002"}
	sw := &topology.Vertex{ID: "S1", Vertices: map[string]*topology.Vertex{"I1": n1, "I2": n2}}
	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{"S1": sw}}

	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, true, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=S1\n", buf.String())
}

// TestToTreeTopologySkeletonOnlyFullyTrimmedTiers verifies that when
// trimTiers removes every fabric tier for an instance, the resulting bare
// compute-node vertex placed directly under the tree root is not emitted as
// a switch under skeleton-only.
func TestToTreeTopologySkeletonOnlyFullyTrimmedTiers(t *testing.T) {
	topo := topology.NewClusterTopology()
	topo.Append(&topology.InstanceTopology{
		InstanceID:  "instance-1",
		FabricTiers: topology.ClosestFirstFabricTiers("fabric-0", "fabric-1"),
	})

	// trimTiers=2 clips every fabric tier; the instance itself becomes a
	// direct child of the tree root, with no switch wrapping it.
	graph := topo.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"instance-1": "node-1"},
	}}, 2, false)

	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(graph, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, true, false)
	require.Nil(t, httpErr)
	require.Equal(t, "", buf.String())
}

// TestToTreeTopologySkeletonOnlyComposesWithTrimTiers verifies that
// skeleton-only "top-level" means the highest surviving tier after
// trimTiers has already clipped the fabric path at graph-construction time,
// not necessarily the physical root of the discovered fabric.
func TestToTreeTopologySkeletonOnlyComposesWithTrimTiers(t *testing.T) {
	topo := topology.NewClusterTopology()
	topo.Append(&topology.InstanceTopology{
		InstanceID:  "instance-1",
		FabricTiers: topology.ClosestFirstFabricTiers("fabric-0", "fabric-1", "fabric-2"),
	})

	// trimTiers=1 clips the physical root (fabric-2); fabric-1 becomes the
	// top-level tier the tree translator ever sees.
	graph := topo.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"instance-1": "node-1"},
	}}, 1, false)

	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(graph, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, true, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=fabric-1\n", buf.String())
}

// TestToTreeTopologySkeletonOnlyDeepTree verifies the cutoff holds for a tree
// with more than two switch tiers below the top level: only the top-level
// switch is emitted, regardless of how many tiers exist beneath it.
func TestToTreeTopologySkeletonOnlyDeepTree(t *testing.T) {
	leaf := &topology.Vertex{ID: "I1", Name: "Node001"}
	tier3 := &topology.Vertex{ID: "T3", Vertices: map[string]*topology.Vertex{"I1": leaf}}
	tier2 := &topology.Vertex{ID: "T2", Vertices: map[string]*topology.Vertex{"T3": tier3}}
	tier1 := &topology.Vertex{ID: "T1", Vertices: map[string]*topology.Vertex{"T2": tier2}}
	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{"T1": tier1}}

	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, true, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=T1\n", buf.String())

	// Sanity check the non-skeleton path still emits every tier.
	buf.Reset()
	_, httpErr = nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=T1 Switches=T2\nSwitchName=T2 Switches=T3\nSwitchName=T3 Nodes=Node001\n", buf.String())
}

// TestToTreeTopologyNodeNameEqualsPrefix verifies that a node whose name has
// no numeric suffix is kept when its siblings are named with the same prefix
// followed by a number, instead of the two groups overwriting each other.
func TestToTreeTopologyNodeNameEqualsPrefix(t *testing.T) {
	n0 := &topology.Vertex{ID: "I0", Name: "gpu"}
	n1 := &topology.Vertex{ID: "I1", Name: "gpu1"}
	n2 := &topology.Vertex{ID: "I2", Name: "gpu2"}
	sw := &topology.Vertex{ID: "S1", Vertices: map[string]*topology.Vertex{"I0": n0, "I1": n1, "I2": n2}}
	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{"S1": sw}}

	cfg := &Config{Plugin: topology.TopologyTree}
	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, "SwitchName=S1 Nodes=gpu,gpu[1-2]\n", buf.String())
}

// mixedDepthGraph returns the graph a provider builds when n1 and n2 attach
// to nn-3 directly, while n3 and n4 attach to nn-4 below it, for example AWS
// instance types with 3 and 4 network nodes in the same network.
func mixedDepthGraph(normalize bool) *topology.Graph {
	topo := topology.NewClusterTopology()
	for _, id := range []string{"i1", "i2"} {
		topo.Append(&topology.InstanceTopology{InstanceID: id, FabricTiers: topology.RootFirstFabricTiers("nn-1", "nn-2", "nn-3")})
	}
	for _, id := range []string{"i3", "i4"} {
		topo.Append(&topology.InstanceTopology{InstanceID: id, FabricTiers: topology.RootFirstFabricTiers("nn-1", "nn-2", "nn-3", "nn-4")})
	}
	return topo.ToGraph("test", []topology.ComputeInstances{{
		Instances: map[string]string{"i1": "n1", "i2": "n2", "i3": "n3", "i4": "n4"},
	}}, 0, normalize)
}

// TestToTreeTopologyNodesAndSwitchesOnOneSwitch verifies that a switch with
// both compute nodes and child switches is written once, with its nodes moved
// to a new child switch. Slurm fails with "Switch (nn-3) has already been
// defined" when a switch is declared twice.
func TestToTreeTopologyNodesAndSwitchesOnOneSwitch(t *testing.T) {
	graph := mixedDepthGraph(false)
	nt, err := NewNetworkTopology(graph, &Config{Plugin: topology.TopologyTree})
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	topologies, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, `SwitchName=nn-1 Switches=nn-2
SwitchName=nn-2 Switches=nn-3
SwitchName=nn-3 Switches=nn-4,nn-3-nodes
SwitchName=nn-3-nodes Nodes=n[1-2]
SwitchName=nn-4 Nodes=n[3-4]
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("n1", topologies)
	require.Nil(t, httpErr)
	require.Equal(t, "default:nn-1:nn-2:nn-3:nn-3-nodes", spec)
	spec, httpErr = nt.GetNodeTopologySpec("n3", topologies)
	require.Nil(t, httpErr)
	require.Equal(t, "default:nn-1:nn-2:nn-3:nn-4", spec)

	// The provider graph is not modified.
	nn3 := graph.Tiers.Vertices["nn-1"].Vertices["nn-2"].Vertices["nn-3"]
	require.ElementsMatch(t, []string{"i1", "i2", "nn-4"}, slices.Collect(maps.Keys(nn3.Vertices)))
}

// TestToTreeTopologyNodesAndSwitchesNamedSwitches verifies that the new switch
// is named after the switch name when the provider sets one.
func TestToTreeTopologyNodesAndSwitchesNamedSwitches(t *testing.T) {
	nt, err := NewNetworkTopology(mixedDepthGraph(true), &Config{Plugin: topology.TopologyTree})
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, `# switch.3.1=nn-1
SwitchName=switch.3.1 Switches=switch.2.1
# switch.2.1=nn-2
SwitchName=switch.2.1 Switches=switch.1.1
# switch.1.1=nn-3
SwitchName=switch.1.1 Switches=switch.1.2,switch.1.1-nodes
# switch.1.1-nodes=nn-3-nodes
SwitchName=switch.1.1-nodes Nodes=n[1-2]
# switch.1.2=nn-4
SwitchName=switch.1.2 Nodes=n[3-4]
`, buf.String())
}

// TestToTreeTopologyNodesAndSwitchesNameTaken verifies that the new switch
// does not reuse the ID of an existing switch.
func TestToTreeTopologyNodesAndSwitchesNameTaken(t *testing.T) {
	n1 := &topology.Vertex{ID: "I1", Name: "n1"}
	n2 := &topology.Vertex{ID: "I2", Name: "n2"}
	n3 := &topology.Vertex{ID: "I3", Name: "n3"}
	taken := &topology.Vertex{ID: "S1-nodes", Vertices: map[string]*topology.Vertex{"I2": n2}}
	s2 := &topology.Vertex{ID: "S2", Vertices: map[string]*topology.Vertex{"I3": n3}}
	s1 := &topology.Vertex{ID: "S1", Vertices: map[string]*topology.Vertex{"I1": n1, "S2": s2}}
	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{"S1": s1, "S1-nodes": taken}}

	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, &Config{Plugin: topology.TopologyTree})
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, `SwitchName=S1 Switches=S2,S1-nodes-2
SwitchName=S1-nodes Nodes=n2
SwitchName=S1-nodes-2 Nodes=n1
SwitchName=S2 Nodes=n3
`, buf.String())
}

// TestToTreeTopologyNodesAndSwitchesNameEqualsID verifies that when a switch
// name equals its ID, the new switch is declared under the same name that the
// node topology spec uses.
func TestToTreeTopologyNodesAndSwitchesNameEqualsID(t *testing.T) {
	n1 := &topology.Vertex{ID: "I1", Name: "n1"}
	n2 := &topology.Vertex{ID: "I2", Name: "n2"}
	s2 := &topology.Vertex{ID: "S2", Name: "S2", Vertices: map[string]*topology.Vertex{"I2": n2}}
	s1 := &topology.Vertex{ID: "S1", Name: "S1", Vertices: map[string]*topology.Vertex{"I1": n1, "S2": s2}}
	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{"S1": s1}}

	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, &Config{Plugin: topology.TopologyTree})
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	topologies, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, `# S1=S1
SwitchName=S1 Switches=S2,S1-nodes
# S1-nodes=S1-nodes
SwitchName=S1-nodes Nodes=n1
# S2=S2
SwitchName=S2 Nodes=n2
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("n1", topologies)
	require.Nil(t, httpErr)
	require.Equal(t, "default:S1:S1-nodes", spec)
}

// TestToTreeTopologyNodesAndSwitchesLongName verifies that the new switch
// keeps to the 64 characters slurmctld accepts for a switch name, also when
// the shortened name is taken and gets a number.
func TestToTreeTopologyNodesAndSwitchesLongName(t *testing.T) {
	prefix := strings.Repeat("a", 58)
	root := &topology.Vertex{Vertices: map[string]*topology.Vertex{}}
	for i, id := range []string{prefix + "01", prefix + "02"} {
		node := &topology.Vertex{ID: fmt.Sprintf("I%d", i), Name: fmt.Sprintf("n%d", i)}
		below := &topology.Vertex{ID: fmt.Sprintf("J%d", i), Name: fmt.Sprintf("m%d", i)}
		child := &topology.Vertex{ID: fmt.Sprintf("S%d", i), Vertices: map[string]*topology.Vertex{below.ID: below}}
		root.Vertices[id] = &topology.Vertex{ID: id, Vertices: map[string]*topology.Vertex{node.ID: node, child.ID: child}}
	}

	nt, err := NewNetworkTopology(&topology.Graph{Tiers: root}, &Config{Plugin: topology.TopologyTree})
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, fmt.Sprintf(`SwitchName=%[1]s01 Switches=S0,%[1]s-nodes
SwitchName=%[1]s02 Switches=S1,%[2]s-nodes-2
SwitchName=S0 Nodes=m0
SwitchName=%[1]s-nodes Nodes=n0
SwitchName=S1 Nodes=m1
SwitchName=%[2]s-nodes-2 Nodes=n1
`, prefix, prefix[:56]), buf.String())
	require.Len(t, prefix+"-nodes", 64)
	require.Len(t, prefix[:56]+"-nodes-2", 64)
}

// TestToTreeTopologyNodesAndSwitchesLongNameMultibyte verifies that a
// character the 64 character limit would cut in two is left out whole.
func TestToTreeTopologyNodesAndSwitchesLongNameMultibyte(t *testing.T) {
	prefix := strings.Repeat("a", 57)
	n1 := &topology.Vertex{ID: "I1", Name: "n1"}
	n2 := &topology.Vertex{ID: "I2", Name: "n2"}
	s2 := &topology.Vertex{ID: "S2", Vertices: map[string]*topology.Vertex{"I2": n2}}
	s1 := &topology.Vertex{ID: prefix + "界", Vertices: map[string]*topology.Vertex{"I1": n1, "S2": s2}}
	treeRoot := &topology.Vertex{Vertices: map[string]*topology.Vertex{s1.ID: s1}}

	nt, err := NewNetworkTopology(&topology.Graph{Tiers: treeRoot}, &Config{Plugin: topology.TopologyTree})
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	_, httpErr := nt.GenerateTopologyConfig(buf, false, false)
	require.Nil(t, httpErr)
	require.Equal(t, fmt.Sprintf(`SwitchName=%[1]s界 Switches=S2,%[1]s-nodes
SwitchName=S2 Nodes=n2
SwitchName=%[1]s-nodes Nodes=n1
`, prefix), buf.String())
}
