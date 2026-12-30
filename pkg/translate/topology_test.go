// SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const (
	testTreeConfig = `SwitchName=S1 Switches=S[2-3]
SwitchName=S2 Nodes=Node[201-202,205]
SwitchName=S3 Nodes=Node[304-306]
`

	testBlockConfig1_1 = `# block001=B1
BlockName=block001 Nodes=Node[104-106]
# block002=B2
BlockName=block002 Nodes=Node[201-202,205]
BlockSizes=3
`

	testBlockConfig1_2 = `# block001=B1
BlockName=block001 Nodes=Node[104-106]
# block002=B2
BlockName=block002 Nodes=Node[201-202,205]
# block003=B3
BlockName=block003 Nodes=Node[304-306]
# block004=B4
BlockName=block004 Nodes=Node[401-403]
BlockSizes=3
`

	testBlockConfigDiffNumNodes = `# block001=B1
BlockName=block001 Nodes=Node[104-106]
# block002=B2
BlockName=block002 Nodes=Node[201-202,205-206]
BlockSizes=3,6
`

	testBlockConfig2 = `# block001=B1
BlockName=block001 Nodes=Node[104-106]
# block002=B2
BlockName=block002 Nodes=Node[201-202,205]
# block003=B3
BlockName=block003 Nodes=Node[301-303]
# block004=B4
BlockName=block004 Nodes=Node[401-403]
BlockSizes=3
`

	testBlockConfigDFS = `# block001=B1
BlockName=block001 Nodes=Node202
# block002=B2
BlockName=block002 Nodes=Node104
# block003=B2
BlockName=block003 Nodes=Node105
# block004=B3
BlockName=block004 Nodes=Node205
BlockSizes=1
`

	shortNameExpectedResult = `# switch.3.1=hpcislandid-1
SwitchName=switch.3.1 Switches=switch.2.[1-2]
# switch.2.1=network-block-1
SwitchName=switch.2.1 Switches=switch.1.1
# switch.2.2=network-block-2
SwitchName=switch.2.2 Switches=switch.1.2
# switch.1.1=local-block-1
SwitchName=switch.1.1 Nodes=node-1
# switch.1.2=local-block-2
SwitchName=switch.1.2 Nodes=node-2
`
)

func TestValidateConfig(t *testing.T) {
	emptyRoot := &topology.Graph{}
	emptyBlockRoot := &topology.Graph{Domains: topology.NewDomainMap()}
	domains := topology.NewDomainMap()
	domains.AddHost("domain-1", "instance-1", "node-1")
	blockRoot := &topology.Graph{Domains: domains}

	testCases := []struct {
		name string
		root *topology.Graph
		cfg  *Config
		err  string
	}{
		{
			name: "Case 1: empty config",
			root: emptyRoot,
			cfg:  &Config{},
			err:  `unsupported topology plugin ""`,
		},
		{
			name: "Case 2: missing tree root",
			root: emptyRoot,
			cfg: &Config{
				Plugin: topology.TopologyTree,
			},
			err: "missing tree topology",
		},
		{
			name: "Case 3: missing block root",
			root: emptyRoot,
			cfg: &Config{
				Plugin: topology.TopologyBlock,
			},
			err: "missing block topology",
		},
		{
			name: "Case 3.1: nil block root",
			cfg: &Config{
				Plugin: topology.TopologyBlock,
			},
			err: "missing block topology",
		},
		{
			name: "Case 3.2: empty block root",
			root: emptyBlockRoot,
			cfg: &Config{
				Plugin: topology.TopologyBlock,
			},
			err: "block topology contains no accelerator domains",
		},
		{
			name: "Case 4: mutually exclusive parameters",
			root: emptyRoot,
			cfg: &Config{
				Plugin:     topology.TopologyTree,
				Topologies: map[string]*TopologySpec{"topo": nil},
			},
			err: "plugin and topologies parameters are mutually exclusive",
		},
		{
			name: "Case 5: missing plugin in topology spec",
			root: emptyRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {}},
			},
			err: `unsupported topology plugin "" for topology "topo"`,
		},
		{
			name: "Case 6: missing tree root in topology spec",
			root: emptyRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {Plugin: topology.TopologyTree}},
			},
			err: `missing tree topology for topology "topo"`,
		},
		{
			name: "Case 7: missing block root in topology spec",
			root: emptyRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {Plugin: topology.TopologyBlock}},
			},
			err: `missing block topology for topology "topo"`,
		},
		{
			name: "Case 7.1: nil block root in topology spec",
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {Plugin: topology.TopologyBlock}},
			},
			err: `missing block topology for topology "topo"`,
		},
		{
			name: "Case 7.2: empty block root in topology spec",
			root: emptyBlockRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {
						Plugin: topology.TopologyBlock,
						Nodes:  []string{"node-1"},
					},
				},
			},
			err: `block topology for topology "topo" contains no accelerator domains`,
		},
		{
			name: "Case 8: missing nodes in topology spec",
			root: blockRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {Plugin: topology.TopologyBlock}},
			},
			err: `topology "topo" specifies no nodes`,
		},
		{
			name: "Case 8: missing nodes in topology spec",
			root: emptyRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {Plugin: topology.TopologyFlat}},
			},
		},
		{
			name: "Case 9: block name with cluster-wide tree plugin",
			root: emptyRoot,
			cfg: &Config{
				Plugin: topology.TopologyTree,
				BlockName: &BlockNameConfig{
					NodeNameRegexp: `^node([0-9]+)$`,
					Format:         `block${1}`,
				},
			},
			err: `blockName is only supported with plugin "topology/block"`,
		},
		{
			name: "Case 10: block name with per-topology tree plugin",
			root: emptyRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {
						Plugin: topology.TopologyTree,
						BlockName: &BlockNameConfig{
							NodeNameRegexp: `^node([0-9]+)$`,
							Format:         `block${1}`,
						},
						Nodes: []string{"node001"},
					},
				},
			},
			err: `topology "topo": blockName is only supported with plugin "topology/block"`,
		},
		{
			name: "Case 11: per-topology block name format with a space",
			root: emptyRoot,
			cfg: &Config{
				Topologies: map[string]*TopologySpec{
					"topo": {
						Plugin: topology.TopologyBlock,
						BlockName: &BlockNameConfig{
							NodeNameRegexp: `^node([0-9]+)$`,
							Format:         `block ${1}`,
						},
						Nodes: []string{"node001"},
					},
				},
			},
			err: `topology "topo": blockName.format "block ${1}" contains ' ', which topology.yaml cannot represent`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewNetworkTopology(tc.root, tc.cfg)
			if len(tc.err) != 0 {
				require.EqualError(t, err, tc.err)
			} else {
				require.NoError(t, err)
			}
		})
	}

}

func testDomainMap(domains map[string]map[string]string) topology.DomainMap {
	domainMap := topology.NewDomainMap()
	for domainName, hosts := range domains {
		for hostName, instanceID := range hosts {
			domainMap.AddHost(domainName, instanceID, hostName)
		}
	}

	return domainMap
}

func TestToTreeTopology(t *testing.T) {
	v, _ := GetTreeTestSet(false)
	cfg := &Config{
		Plugin: topology.TopologyTree,
	}
	nt, _ := NewNetworkTopology(v, cfg)
	expected := map[string][]string{
		"":    {"S1"},
		"S1":  {"S2", "S3"},
		"S2":  {"I21", "I22", "I25"},
		"S3":  {"I34", "I35", "I36"},
		"I21": {},
		"I22": {},
		"I25": {},
		"I34": {},
		"I35": {},
		"I36": {},
	}
	require.Equal(t, expected, nt.tree)

	part := nt.getPartitionTree([]string{"I34", "I35"})
	expected = map[string][]string{
		"":   {"S1"},
		"S1": {"S3"},
		"S3": {"I34", "I35"},
	}

	require.Equal(t, expected, part)

	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, testTreeConfig, buf.String())
}

func TestToBlockTopology(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{3},
	}
	nt, _ := NewNetworkTopology(v, cfg)
	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, testBlockConfig1_1, buf.String())
}

func TestToBlockTopologyWithFormattedBlockNames(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			NodeNameRegexp: `^Node([0-9])[0-9]{2}$`,
			Format:         `domain${1}`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# domain1=B1
BlockName=domain1 Nodes=Node[104-106]
# domain2=B2
BlockName=domain2 Nodes=Node[201-202,205]
BlockSizes=3,6
`, buf.String())
	require.Equal(t, "block001", nt.blocks[0].id)
	require.Equal(t, "block002", nt.blocks[1].id)

	buf.Reset()
	require.Nil(t, nt.Generate(buf))
	require.Contains(t, buf.String(), "BlockName=domain1 ")

	spec, httpErr := nt.GetNodeTopologySpec("Node104", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "default:domain1", spec)
}

func TestCompareNatural(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"rack2", "rack10", -1},
		{"rack10", "rack2", 1},
		{"block2", "block10", -1},
		{"pod1_rack2", "pod1_rack10", -1},
		{"pod1_rack10", "pod4_rack2", -1},
		{"pod1_rack15", "pod4_rack2", -1},
		{"x9y", "x10y", -1},
		{"a1b2", "a1b10", -1},
		// Equal numeric value with different zero padding falls back to a
		// plain string comparison, keeping the ordering deterministic.
		{"rack02", "rack2", -1},
		{"rack2", "rack02", 1},
		// All-zero digit runs compare as numeric value 0.
		{"0", "00", -1},
		{"00", "0", 1},
		{"rack0", "rack1", -1},
		{"rack00", "rack01", -1},
		// Digit runs too long for integer parsing still compare by value.
		{"r99999999999999999999", "r100000000000000000000", -1},
		{"a", "a", 0},
		{"a", "ab", -1},
		{"ab", "a", 1},
		{"", "", 0},
		{"", "a", -1},
		{"a", "", 1},
	}
	for _, c := range cases {
		require.Equal(t, c.want, compareNatural(c.a, c.b), "compareNatural(%q, %q)", c.a, c.b)
	}
}

// getUUIDScrambledBlockTestSet mirrors the production report: accelerator
// domains named by IMEX cluster UUID, whose alphabetical order scatters the
// pod/rack block names derived from node names across pods. Domain order is
// 0811a959 (pod4_rack2), 5a2b3c4d (pod1_rack10), 9e8d7c6b (pod1_rack2),
// fb847edf (pod1_rack15).
func getUUIDScrambledBlockTestSet() *topology.Graph {
	domains := testDomainMap(map[string]map[string]string{
		"0811a959": {"blc-p4-r2-ct01": "I1", "blc-p4-r2-ct02": "I2"},
		"5a2b3c4d": {"blc-p1-r10-ct01": "I3", "blc-p1-r10-ct02": "I4"},
		"9e8d7c6b": {"blc-p1-r2-ct01": "I5", "blc-p1-r2-ct02": "I6"},
		"fb847edf": {"blc-p1-r15-ct01": "I7", "blc-p1-r15-ct02": "I8"},
	})
	return &topology.Graph{Domains: domains}
}

func uuidScrambledBlockName() *BlockNameConfig {
	return &BlockNameConfig{
		NodeNameRegexp: `^blc-p([1-4])-r([0-9]+)-ct[0-9]+$`,
		Format:         `pod${1}_rack${2}`,
	}
}

// TestToBlockTopologyOrdersBlocksByFormattedName verifies that with blockName
// configured the emitted BlockName lines follow the formatted block names
// (numeric-aware) instead of the accelerator domain order, so Slurm block
// indices group racks by pod rather than scattering them by IMEX cluster UUID.
func TestToBlockTopologyOrdersBlocksByFormattedName(t *testing.T) {
	v := getUUIDScrambledBlockTestSet()
	cfg := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: uuidScrambledBlockName(),
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# pod1_rack2=9e8d7c6b
BlockName=pod1_rack2 Nodes=blc-p1-r2-ct[01-02]
# pod1_rack10=5a2b3c4d
BlockName=pod1_rack10 Nodes=blc-p1-r10-ct[01-02]
# pod1_rack15=fb847edf
BlockName=pod1_rack15 Nodes=blc-p1-r15-ct[01-02]
# pod4_rack2=0811a959
BlockName=pod4_rack2 Nodes=blc-p4-r2-ct[01-02]
BlockSizes=2,4,8
`, buf.String())

	// Node topology specs reference the formatted block names regardless of
	// emission order.
	spec, httpErr := nt.GetNodeTopologySpec("blc-p1-r2-ct01", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "default:pod1_rack2", spec)
}

// TestToBlockTopologyOrdersBlocksByFormattedNameWithBlockSizes verifies the
// same ordering when configured BlockSizes activate the complementing path,
// which rebuilds the block list from the domain tree.
func TestToBlockTopologyOrdersBlocksByFormattedNameWithBlockSizes(t *testing.T) {
	v := getUUIDScrambledBlockTestSet()
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{2, 4},
		BlockName:  uuidScrambledBlockName(),
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# pod1_rack2=9e8d7c6b
BlockName=pod1_rack2 Nodes=blc-p1-r2-ct[01-02]
# pod1_rack10=5a2b3c4d
BlockName=pod1_rack10 Nodes=blc-p1-r10-ct[01-02]
# pod1_rack15=fb847edf
BlockName=pod1_rack15 Nodes=blc-p1-r15-ct[01-02]
# pod4_rack2=0811a959
BlockName=pod4_rack2 Nodes=blc-p4-r2-ct[01-02]
BlockSizes=2,4
`, buf.String())
}

// TestToBlockTopologyOrdersBlocksByFormattedNameWithPaddedBlockSizes verifies
// that root-level padding placeholders stay at the end of the topology rather
// than sorting before real formatted names (for example "block004" before
// "pod1_rack2"), preserving Slurm's power-of-2 BlockSizes alignment.
func TestToBlockTopologyOrdersBlocksByFormattedNameWithPaddedBlockSizes(t *testing.T) {
	domains := testDomainMap(map[string]map[string]string{
		"0811a959": {"blc-p4-r2-ct01": "I1", "blc-p4-r2-ct02": "I2"},
		"5a2b3c4d": {"blc-p1-r10-ct01": "I3", "blc-p1-r10-ct02": "I4"},
		"9e8d7c6b": {"blc-p1-r2-ct01": "I5", "blc-p1-r2-ct02": "I6"},
	})
	v := &topology.Graph{Domains: domains}
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{2, 4},
		BlockName:  uuidScrambledBlockName(),
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# pod1_rack2=9e8d7c6b
BlockName=pod1_rack2 Nodes=blc-p1-r2-ct[01-02]
# pod1_rack10=5a2b3c4d
BlockName=pod1_rack10 Nodes=blc-p1-r10-ct[01-02]
# pod4_rack2=0811a959
BlockName=pod4_rack2 Nodes=blc-p4-r2-ct[01-02]
BlockName=block004
BlockSizes=2,4
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("blc-p1-r10-ct01", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "default:pod1_rack10", spec)
}

// TestToBlockTopologyOrdersDualLevelBlocksByFormattedNamePreservingPadding
// verifies that for dual-level (sub-domain) topologies, ordering happens at the
// domain and sub-domain levels so intra-domain padding placeholders remain
// attached to their parent domain instead of shifting later domains across
// BlockSizes aggregate boundaries.
func TestToBlockTopologyOrdersDualLevelBlocksByFormattedNamePreservingPadding(t *testing.T) {
	domains := topology.NewDomainMap()
	// Domain "ffff" has 1 sub-domain (pod1_rack2) and must be padded to 2 base
	// blocks to match domain "0000" (which has 2 sub-domains: pod4_rack10 and
	// pod4_rack2). Despite "0000" < "ffff", pod1 must sort first with its
	// intra-domain placeholder at slot 1, and pod4's sub-domains must sort
	// naturally (rack2 before rack10) at slots 2-3.
	domains.AddHostInfo(&topology.HostInfo{Domain: "ffff", SubDomain: "sub-z", HostName: "blc-p1-r2-ct01", InstanceID: "I1"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "ffff", SubDomain: "sub-z", HostName: "blc-p1-r2-ct02", InstanceID: "I2"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "0000", SubDomain: "sub-b", HostName: "blc-p4-r10-ct01", InstanceID: "I3"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "0000", SubDomain: "sub-b", HostName: "blc-p4-r10-ct02", InstanceID: "I4"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "0000", SubDomain: "sub-a", HostName: "blc-p4-r2-ct01", InstanceID: "I5"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "0000", SubDomain: "sub-a", HostName: "blc-p4-r2-ct02", InstanceID: "I6"})

	v := &topology.Graph{Domains: domains}
	cfg := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: uuidScrambledBlockName(),
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# pod1_rack2=sub-z
BlockName=pod1_rack2 Nodes=blc-p1-r2-ct[01-02]
BlockName=block002
# pod4_rack2=sub-a
BlockName=pod4_rack2 Nodes=blc-p4-r2-ct[01-02]
# pod4_rack10=sub-b
BlockName=pod4_rack10 Nodes=blc-p4-r10-ct[01-02]
BlockSizes=2,4
`, buf.String())
}

// TestToBlockTopologyOrdersBlocksByFormattedNameWithTree verifies that when a
// provider supplies both a switch tree (Tiers) and accelerator domains,
// configuring blockName consistently orders blocks by their formatted name
// rather than by switch-tree BFS order.
func TestToBlockTopologyOrdersBlocksByFormattedNameWithTree(t *testing.T) {
	n1 := &topology.Vertex{ID: "I1", Name: "blc-p4-r2-ct01"}
	n2 := &topology.Vertex{ID: "I2", Name: "blc-p4-r2-ct02"}
	n3 := &topology.Vertex{ID: "I3", Name: "blc-p1-r2-ct01"}
	n4 := &topology.Vertex{ID: "I4", Name: "blc-p1-r2-ct02"}

	// Switch S1 (visited first in BFS) holds pod4_rack2; S2 holds pod1_rack2.
	s1 := &topology.Vertex{ID: "S1", Vertices: map[string]*topology.Vertex{"I1": n1, "I2": n2}}
	s2 := &topology.Vertex{ID: "S2", Vertices: map[string]*topology.Vertex{"I3": n3, "I4": n4}}
	root := &topology.Vertex{Vertices: map[string]*topology.Vertex{"S1": s1, "S2": s2}}

	domains := testDomainMap(map[string]map[string]string{
		"0811a959": {n1.Name: n1.ID, n2.Name: n2.ID},
		"9e8d7c6b": {n3.Name: n3.ID, n4.Name: n4.ID},
	})
	v := &topology.Graph{Tiers: root, Domains: domains}
	cfg := &Config{
		Plugin:    topology.TopologyBlock,
		BlockName: uuidScrambledBlockName(),
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# pod1_rack2=9e8d7c6b
BlockName=pod1_rack2 Nodes=blc-p1-r2-ct[01-02]
# pod4_rack2=0811a959
BlockName=pod4_rack2 Nodes=blc-p4-r2-ct[01-02]
BlockSizes=2,4
`, buf.String())
}

func TestFreeBlockName(t *testing.T) {
	seen := map[string]string{"block002": "b1", "block003": "b2", "rack": "b3", "block9": "b4"}
	cases := []struct {
		name string
		want string
	}{
		{"block001", "block001"}, // free: unchanged
		{"block002", "block004"}, // taken, block003 also taken: next free, width preserved
		{"block003", "block004"}, // taken: next free
		{"rack", "rack2"},        // no trailing digits: counter appended
		{"block9", "block10"},    // width grows past the original digits
	}
	for _, c := range cases {
		require.Equal(t, c.want, freeBlockName(c.name, seen), "freeBlockName(%q)", c.name)
	}
}

// TestToBlockTopologyPlaceholderNameCollision verifies that a padding
// placeholder whose sequential default name collides with a real formatted
// block name is renamed instead of failing generation with a duplicate-name
// error. Before the fix, tree-level ordering moved the placeholder onto slot 2
// (default name "block002"), colliding with the real block formatted from n002,
// and cluster-wide generation returned HTTP 400 for a previously valid config.
func TestToBlockTopologyPlaceholderNameCollision(t *testing.T) {
	domains := topology.NewDomainMap()
	domains.AddHostInfo(&topology.HostInfo{Domain: "ffff", SubDomain: "sub-z", HostName: "n001", InstanceID: "I1"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "0000", SubDomain: "sub-a", HostName: "n002", InstanceID: "I2"})
	domains.AddHostInfo(&topology.HostInfo{Domain: "0000", SubDomain: "sub-b", HostName: "n003", InstanceID: "I3"})

	v := &topology.Graph{Domains: domains}
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			NodeNameRegexp: `^n([0-9]{3})$`,
			Format:         `block${1}`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	// Real names block001..block003 are reserved up front; the placeholder on
	// slot 2 keeps its slot but is renamed to the next free name, block004.
	require.Equal(t, `# block001=sub-z
BlockName=block001 Nodes=n001
BlockName=block004
# block002=sub-a
BlockName=block002 Nodes=n002
# block003=sub-b
BlockName=block003 Nodes=n003
BlockSizes=1,2
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("n002", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "default:block002", spec)
}

// getBlockTestSetWithMismatchedHostnames mirrors the production report: one
// accelerator domain ("domainA") has hosts whose names encode two different
// network blocks ("b008" and "b031"), while another domain ("domainB") is
// internally consistent.
func getBlockTestSetWithMismatchedHostnames() *topology.Graph {
	domains := testDomainMap(map[string]map[string]string{
		"domainA": {"gpu-b008-srv1": "I1", "gpu-b031-srv2": "I2"},
		"domainB": {"gpu-b010-srv1": "I3", "gpu-b010-srv2": "I4"},
	})
	return &topology.Graph{Domains: domains}
}

func TestToBlockTopologySkipsInconsistentDomain(t *testing.T) {
	v := getBlockTestSetWithMismatchedHostnames()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			NodeNameRegexp: `^gpu-b([0-9]{3})-srv[0-9]+$`,
			Format:         `block${1}`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# block010=domainB
BlockName=block010 Nodes=gpu-b010-srv[1-2]
BlockSizes=2
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("gpu-b010-srv1", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "default:block010", spec)

	// gpu-b008-srv1 belonged to the dropped domainA (its hosts disagree on
	// the derived name); its stale blockID from initBlocks must be cleared,
	// not left pointing at a block that no longer appears in the emitted
	// BlockName= lines.
	spec, httpErr = nt.GetNodeTopologySpec("gpu-b008-srv1", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "", spec)
}

func TestToBlockTopologySkipsUnmatchedHostname(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			// Matches only domain B1's nodes (Node104-106); B2's nodes
			// (Node201, Node202, Node205) don't match and must be dropped
			// without aborting generation of B1's block.
			NodeNameRegexp: `^Node1[0-9]{2}$`,
			Format:         `domain1`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# domain1=B1
BlockName=domain1 Nodes=Node[104-106]
BlockSizes=3
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("Node201", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "", spec)
}

func TestToBlockTopologySkipsEmptyName(t *testing.T) {
	domains := testDomainMap(map[string]map[string]string{
		"domainGood":  {"host-42": "I1"},
		"domainEmpty": {"host-": "I2"}, // capture group matches no digits, so format expands to ""
	})
	v := &topology.Graph{Domains: domains}
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			NodeNameRegexp: `^host-([0-9]*)$`,
			Format:         `${1}`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	require.Nil(t, nt.Generate(buf))
	require.Equal(t, `# 42=domainGood
BlockName=42 Nodes=host-42
BlockSizes=1
`, buf.String())

	spec, httpErr := nt.GetNodeTopologySpec("host-", nil)
	require.Nil(t, httpErr)
	require.Equal(t, "", spec)
}

func TestToBlockTopologyDuplicateNamesStillFail(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			NodeNameRegexp: `^Node[0-9]+$`,
			Format:         `shared`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	httpErr := nt.Generate(buf)
	require.NotNil(t, httpErr)
	require.Contains(t, httpErr.Error(), `produce duplicate block name "shared"`)
}

func TestToBlockTopologyAllBlocksDroppedFails(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
		BlockName: &BlockNameConfig{
			// Matches none of the nodes in either domain, so both blocks are
			// dropped: nothing is left to write a topology/block config from.
			NodeNameRegexp: `^gpu-b([0-9]{3})$`,
			Format:         `block${1}`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	httpErr := nt.Generate(buf)
	require.NotNil(t, httpErr)
	require.Contains(t, httpErr.Error(), "all blocks were dropped")
}

func TestToBlockTopologyAllBlocksDroppedFailsWithPaddedBlockSizes(t *testing.T) {
	// complementBlocks pads the block list with node-less placeholder slots to
	// fill out the requested BlockSizes shape. formatBlockName always keeps a
	// node-less block regardless of blockName errors, so a plain "kept is empty"
	// check would miss this: every real, node-carrying block gets dropped, but a
	// placeholder survives and len(kept) != 0.
	domains := testDomainMap(map[string]map[string]string{
		"d1": {"h1": "I1", "h2": "I2"},
		"d2": {"h3": "I3", "h4": "I4"},
		"d3": {"h5": "I5", "h6": "I6"},
	})
	v := &topology.Graph{Domains: domains}
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{4, 8, 16},
		BlockName: &BlockNameConfig{
			NodeNameRegexp: `^nomatch$`,
			Format:         `x`,
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	buf := &bytes.Buffer{}
	httpErr := nt.Generate(buf)
	require.NotNil(t, httpErr)
	require.Contains(t, httpErr.Error(), "all blocks were dropped")
}

func TestBlockNameFormatter(t *testing.T) {
	t.Run("unanchored match", func(t *testing.T) {
		config := &BlockNameConfig{
			NodeNameRegexp: `d([0-9]{2})-r([0-9]{2})`,
			Format:         `domain${1}_rack${2}`,
		}
		require.NoError(t, ValidateBlockNameConfig(config))
		formatter := compileBlockNameFormatter(config)

		name, err := formatter.formatBlockName("block001", "", []string{
			"gpu-d05-r04-srv4",
			"gpu-d05-r04-srv5",
		})
		require.NoError(t, err)
		require.Equal(t, "domain05_rack04", name)
	})

	t.Run("unmatched node", func(t *testing.T) {
		config := &BlockNameConfig{
			NodeNameRegexp: `^domain([0-9]{3})`,
			Format:         `block${1}`,
		}
		require.NoError(t, ValidateBlockNameConfig(config))
		formatter := compileBlockNameFormatter(config)

		_, err := formatter.formatBlockName("block001", "", []string{"domain001", "legacy001"})
		require.EqualError(t, err, `node "legacy001" in block "block001" does not match nodeNameRegexp "^domain([0-9]{3})"`)
	})

	t.Run("nodes produce different names", func(t *testing.T) {
		config := &BlockNameConfig{
			NodeNameRegexp: `^domain([0-9]{3})`,
			Format:         `block${1}`,
		}
		require.NoError(t, ValidateBlockNameConfig(config))
		formatter := compileBlockNameFormatter(config)

		_, err := formatter.formatBlockName("block001", "", []string{"domain001", "domain002"})
		require.EqualError(t, err, `nodes in block "block001" produce different block names "block001" and "block002"`)
	})

	t.Run("format produces empty name", func(t *testing.T) {
		config := &BlockNameConfig{
			NodeNameRegexp: `^node()$`,
			Format:         `${1}`,
		}
		require.NoError(t, ValidateBlockNameConfig(config))
		formatter := compileBlockNameFormatter(config)

		_, err := formatter.formatBlockName("block001", "", []string{"node"})
		require.EqualError(t, err, `blockName format "${1}" produces an empty name for node "node" in block "block001"`)
	})

	t.Run("empty complemented block keeps default name", func(t *testing.T) {
		config := &BlockNameConfig{
			NodeNameRegexp: `^domain([0-9]{3})`,
			Format:         `block${1}`,
		}
		require.NoError(t, ValidateBlockNameConfig(config))
		formatter := compileBlockNameFormatter(config)

		name, err := formatter.formatBlockName("block005", "", nil)
		require.NoError(t, err)
		require.Equal(t, "block005", name)
	})

	t.Run("different blocks produce duplicate names", func(t *testing.T) {
		config := &BlockNameConfig{
			NodeNameRegexp: `^domain[0-9]{3}`,
			Format:         `shared`,
		}
		require.NoError(t, ValidateBlockNameConfig(config))
		formatter := compileBlockNameFormatter(config)

		_, _, _, err := formatBlockNames([]*blockInfo{
			{id: "block001", nodes: []string{"domain001"}},
			{id: "block002", nodes: []string{"domain002"}},
		}, formatter, "", "")
		require.EqualError(t, err, `blocks "block001" and "block002" produce duplicate block name "shared"`)
	})
}

func TestValidateBlockNameConfigCachesRegexp(t *testing.T) {
	config := &BlockNameConfig{
		NodeNameRegexp: `^node([0-9]+)$`,
		Format:         `block${1}`,
	}

	require.NoError(t, ValidateBlockNameConfig(config))
	compiled := config.compiledRegexp
	require.NotNil(t, compiled)

	require.NoError(t, ValidateBlockNameConfig(config))
	require.Same(t, compiled, config.compiledRegexp)

	config.NodeNameRegexp = `^gpu([0-9]+)$`
	require.NoError(t, ValidateBlockNameConfig(config))
	require.NotSame(t, compiled, config.compiledRegexp)
}

func TestToBlockMultiIBTopology(t *testing.T) {
	v, _ := GetBlockWithMultiIBTestSet()
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{3},
	}
	nt, _ := NewNetworkTopology(v, cfg)
	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, testBlockConfig2, buf.String())
}

func TestToBlockIBTopology(t *testing.T) {
	v, _ := getBlockWithIBTestSet()
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{3},
	}
	nt, _ := NewNetworkTopology(v, cfg)
	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, testBlockConfig1_2, buf.String())
}

func TestToBlockDiffNumNode(t *testing.T) {
	v, _ := getBlockWithDiffNumNodeTestSet()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
	}
	nt, _ := NewNetworkTopology(v, cfg)
	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, testBlockConfigDiffNumNodes, buf.String())
}

func TestToBlockDFSIBTopology(t *testing.T) {
	v, _ := getBlockWithDFSIBTestSet()
	cfg := &Config{
		Plugin:     topology.TopologyBlock,
		BlockSizes: []int{1},
	}
	nt, _ := NewNetworkTopology(v, cfg)
	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, testBlockConfigDFS, buf.String())
}

func TestToSlurmNameShortener(t *testing.T) {
	v := &topology.Vertex{
		Vertices: map[string]*topology.Vertex{
			"hpcislandid-1": {
				ID:   "hpcislandid-1",
				Name: "switch.3.1",
				Vertices: map[string]*topology.Vertex{
					"network-block-1": {
						ID:   "network-block-1",
						Name: "switch.2.1",
						Vertices: map[string]*topology.Vertex{
							"local-block-1": {
								ID:   "local-block-1",
								Name: "switch.1.1",
								Vertices: map[string]*topology.Vertex{
									"node-1-id": {
										ID:   "node-1-id",
										Name: "node-1",
									},
								},
							},
						},
					},
					"network-block-2": {
						ID:   "network-block-2",
						Name: "switch.2.2",
						Vertices: map[string]*topology.Vertex{
							"local-block-2": {
								ID:   "local-block-2",
								Name: "switch.1.2",
								Vertices: map[string]*topology.Vertex{
									"node-2-id": {
										ID:   "node-2-id",
										Name: "node-2",
									},
								},
							},
						},
					},
				},
			},
		},
	}

	root := &topology.Graph{Tiers: v}

	cfg := &Config{
		Plugin: topology.TopologyTree,
	}
	nt, _ := NewNetworkTopology(root, cfg)
	buf := &bytes.Buffer{}
	err := nt.Generate(buf)
	require.Nil(t, err)
	require.Equal(t, shortNameExpectedResult, buf.String())
}

func getBlockWithIBTestSet() (*topology.Graph, map[string]string) {
	//
	//         ------core------
	//        |                |
	//        L1               R1
	//      /    \           /    \
	//    L2      L3       R2      R3
	//    |       |        |       |
	//   ---     ---      ---     ---
	//   I14\    I21\     I34\    I41\
	//   I15-B1  I22-B2   I35-B3  I42-B4
	//   I16/    I25/     I36/    I43/
	//   ---     ---      ---     ---
	//
	instance2node := map[string]string{
		"I14": "Node104", "I15": "Node105", "I16": "Node106",
		"I21": "Node201", "I22": "Node202", "I25": "Node205",
		"I34": "Node304", "I35": "Node305", "I36": "Node306",
		"I41": "Node401", "I42": "Node402", "I43": "Node403",
	}

	n14 := &topology.Vertex{ID: "I14", Name: "Node104"}
	n15 := &topology.Vertex{ID: "I15", Name: "Node105"}
	n16 := &topology.Vertex{ID: "I16", Name: "Node106"}

	n21 := &topology.Vertex{ID: "I21", Name: "Node201"}
	n22 := &topology.Vertex{ID: "I22", Name: "Node202"}
	n25 := &topology.Vertex{ID: "I25", Name: "Node205"}

	n34 := &topology.Vertex{ID: "I34", Name: "Node304"}
	n35 := &topology.Vertex{ID: "I35", Name: "Node305"}
	n36 := &topology.Vertex{ID: "I36", Name: "Node306"}

	n41 := &topology.Vertex{ID: "I41", Name: "Node401"}
	n42 := &topology.Vertex{ID: "I42", Name: "Node402"}
	n43 := &topology.Vertex{ID: "I43", Name: "Node403"}

	l2 := &topology.Vertex{
		ID:       "L2",
		Vertices: map[string]*topology.Vertex{"I14": n14, "I15": n15, "I16": n16},
	}
	l3 := &topology.Vertex{
		ID:       "L3",
		Vertices: map[string]*topology.Vertex{"I21": n21, "I22": n22, "I25": n25},
	}
	l1 := &topology.Vertex{
		ID:       "l1",
		Vertices: map[string]*topology.Vertex{"L2": l2, "L3": l3},
	}

	r2 := &topology.Vertex{
		ID:       "R2",
		Vertices: map[string]*topology.Vertex{"I34": n34, "I35": n35, "I36": n36},
	}
	r3 := &topology.Vertex{
		ID:       "R3",
		Vertices: map[string]*topology.Vertex{"I41": n41, "I42": n42, "I43": n43},
	}
	r1 := &topology.Vertex{
		ID:       "r1",
		Vertices: map[string]*topology.Vertex{"R2": r2, "R3": r3},
	}

	treeRoot := &topology.Vertex{
		Vertices: map[string]*topology.Vertex{"L1": l1, "R1": r1},
	}

	domains := testDomainMap(map[string]map[string]string{
		"B1": {n14.Name: n14.ID, n15.Name: n15.ID, n16.Name: n16.ID},
		"B2": {n21.Name: n21.ID, n22.Name: n22.ID, n25.Name: n25.ID},
		"B3": {n34.Name: n34.ID, n35.Name: n35.ID, n36.Name: n36.ID},
		"B4": {n41.Name: n41.ID, n42.Name: n42.ID, n43.Name: n43.ID},
	})

	root := &topology.Graph{
		Tiers:   treeRoot,
		Domains: domains,
	}
	return root, instance2node
}

func getBlockWithDFSIBTestSet() (*topology.Graph, map[string]string) {
	//
	//     		 ibRoot1
	//       /      |        \
	//   S1         S2         S3
	//   |          |          |
	//   S4        ---         S5
	//   |         I14\        |
	//  ---			  B2      ---
	//  I22-B1     I15/       I25-B3
	//  ---        ---        ---
	//
	instance2node := map[string]string{
		"I14": "Node104", "I15": "Node105",
		"I22": "Node202", "I25": "Node205",
	}

	n14 := &topology.Vertex{ID: "I14", Name: "Node104"}
	n15 := &topology.Vertex{ID: "I15", Name: "Node105"}

	n22 := &topology.Vertex{ID: "I22", Name: "Node202"}
	n25 := &topology.Vertex{ID: "I25", Name: "Node205"}

	sw2 := &topology.Vertex{
		ID:       "S2",
		Vertices: map[string]*topology.Vertex{"I14": n14, "I15": n15},
	}

	sw4 := &topology.Vertex{
		ID:       "S4",
		Vertices: map[string]*topology.Vertex{"I22": n22},
	}

	sw5 := &topology.Vertex{
		ID:       "S5",
		Vertices: map[string]*topology.Vertex{"I25": n25},
	}

	sw3 := &topology.Vertex{
		ID:       "S3",
		Vertices: map[string]*topology.Vertex{"S5": sw5},
	}
	sw1 := &topology.Vertex{
		ID:       "S1",
		Vertices: map[string]*topology.Vertex{"S4": sw4},
	}

	sw0 := &topology.Vertex{
		ID:       "S0",
		Vertices: map[string]*topology.Vertex{"S1": sw1, "S2": sw2, "S3": sw3},
	}

	treeRoot := &topology.Vertex{
		Vertices: map[string]*topology.Vertex{"S0": sw0},
	}

	domains := testDomainMap(map[string]map[string]string{
		"B1": {n22.Name: n22.ID},
		"B2": {n14.Name: n14.ID, n15.Name: n15.ID},
		"B3": {n25.Name: n25.ID},
	})

	root := &topology.Graph{
		Tiers:   treeRoot,
		Domains: domains,
	}
	return root, instance2node
}

func getBlockTestSet() (*topology.Graph, map[string]string) {
	//
	//	---        ---
	//   I14\      I21\
	//   I15-B1    I22-B2
	//   I16/      I25/
	//   ---       ---
	//
	instance2node := map[string]string{
		"I14": "Node104", "I15": "Node105", "I16": "Node106",
		"I21": "Node201", "I22": "Node202", "I25": "Node205",
	}

	n14 := &topology.Vertex{ID: "I14", Name: "Node104"}
	n15 := &topology.Vertex{ID: "I15", Name: "Node105"}
	n16 := &topology.Vertex{ID: "I16", Name: "Node106"}

	n21 := &topology.Vertex{ID: "I21", Name: "Node201"}
	n22 := &topology.Vertex{ID: "I22", Name: "Node202"}
	n25 := &topology.Vertex{ID: "I25", Name: "Node205"}

	domains := testDomainMap(map[string]map[string]string{
		"B1": {n14.Name: n14.ID, n15.Name: n15.ID, n16.Name: n16.ID},
		"B2": {n21.Name: n21.ID, n22.Name: n22.ID, n25.Name: n25.ID},
	})

	root := &topology.Graph{Domains: domains}
	return root, instance2node
}

func getBlockWithDiffNumNodeTestSet() (*topology.Graph, map[string]string) {
	//
	//     ibRoot1
	//        |
	//        S1
	//      /    \
	//    S2      S3
	//    |       |
	//   ---     ---
	//   I14\    I21\
	//   I15-B1  I22-B2
	//   I16/    I25  /
	//           I26 /
	//   ---     ---
	//
	instance2node := map[string]string{
		"I14": "Node104", "I15": "Node105", "I16": "Node106",
		"I21": "Node201", "I22": "Node202", "I25": "Node205", "I26": "Node206",
	}

	n14 := &topology.Vertex{ID: "I14", Name: "Node104"}
	n15 := &topology.Vertex{ID: "I15", Name: "Node105"}
	n16 := &topology.Vertex{ID: "I16", Name: "Node106"}

	n21 := &topology.Vertex{ID: "I21", Name: "Node201"}
	n22 := &topology.Vertex{ID: "I22", Name: "Node202"}
	n25 := &topology.Vertex{ID: "I25", Name: "Node205"}
	n26 := &topology.Vertex{ID: "I26", Name: "Node206"}

	sw2 := &topology.Vertex{
		ID:       "S2",
		Vertices: map[string]*topology.Vertex{"I14": n14, "I15": n15, "I16": n16},
	}
	sw3 := &topology.Vertex{

		ID:       "S3",
		Vertices: map[string]*topology.Vertex{"I21": n21, "I22": n22, "I25": n25, "I26": n26},
	}
	sw1 := &topology.Vertex{
		ID:       "S1",
		Vertices: map[string]*topology.Vertex{"S2": sw2, "S3": sw3},
	}
	treeRoot := &topology.Vertex{
		Vertices: map[string]*topology.Vertex{"S1": sw1},
	}

	domains := testDomainMap(map[string]map[string]string{
		"B1": {n14.Name: n14.ID, n15.Name: n15.ID, n16.Name: n16.ID},
		"B2": {n21.Name: n21.ID, n22.Name: n22.ID, n25.Name: n25.ID, n26.Name: n26.ID},
	})

	root := &topology.Graph{
		Tiers:   treeRoot,
		Domains: domains,
	}
	return root, instance2node
}

func TestGetNodeTopologySpecInTopologyYaml(t *testing.T) {
	node201Id := "Node201"
	node104Id := "Node104"
	node205Id := "Node205"
	node999Id := "Node999"
	expectedNode201Spec := `topo1:IB2:S1:S3`
	expectedNode104Spec := `topo3:block1`
	expectedNode205Spec := `topo1:IB2:S1:S3,topo3:block2`
	expectedNode999Spec := ``

	v, _ := GetBlockWithMultiIBTestSet()
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			"topo1": {
				Plugin: topology.TopologyTree,
				Nodes:  []string{"Node[201,205]"},
			},
			"topo2": {
				Plugin: topology.TopologyTree,
				Nodes:  []string{"NodeIsDown"},
			},
			"topo3": {
				Plugin: topology.TopologyBlock,
				Nodes:  []string{"Node[104-105,107-108,205]"},
			},
			"topo4": {
				Plugin:     topology.TopologyBlock,
				Nodes:      []string{"NodeIsDown"},
				BlockSizes: []int{2},
			},
			"topo5": {
				Plugin:         topology.TopologyFlat,
				ClusterDefault: true,
			},
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.Nil(t, err)
	topologies, err := nt.GetTopologies(false)
	require.Nil(t, err)

	spec, err := nt.GetNodeTopologySpec(node201Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode201Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node104Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode104Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node205Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode205Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node999Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode999Spec, spec)
}

func TestBlockTopologyYamlWithFormattedBlockNames(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			"topo": {
				Plugin:     topology.TopologyBlock,
				BlockSizes: []int{3},
				BlockName: &BlockNameConfig{
					NodeNameRegexp: `^Node([0-9])[0-9]{2}$`,
					Format:         `domain${1}`,
				},
				Nodes: []string{"Node[104-106,201-202,205]"},
			},
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	topologies, httpErr := nt.GetTopologies(false)
	require.Nil(t, httpErr)
	require.Len(t, topologies, 1)
	require.Equal(t, "domain1", topologies[0].Block.Blocks[0].Name)
	require.Equal(t, "domain2", topologies[0].Block.Blocks[1].Name)

	spec, httpErr := nt.GetNodeTopologySpec("Node205", topologies)
	require.Nil(t, httpErr)
	require.Equal(t, "topo:domain2", spec)
}

func TestBlockTopologyYamlBlockNameSkipsInconsistentDomain(t *testing.T) {
	v := getBlockTestSetWithMismatchedHostnames()
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			"topo": {
				Plugin: topology.TopologyBlock,
				BlockName: &BlockNameConfig{
					NodeNameRegexp: `^gpu-b([0-9]{3})-srv[0-9]+$`,
					Format:         `block${1}`,
				},
				Nodes: []string{"gpu-b008-srv1", "gpu-b031-srv2", "gpu-b010-srv1", "gpu-b010-srv2"},
			},
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	topologies, httpErr := nt.GetTopologies(false)
	require.Nil(t, httpErr)
	require.Len(t, topologies, 1)
	require.Len(t, topologies[0].Block.Blocks, 1)
	require.Equal(t, "block010", topologies[0].Block.Blocks[0].Name)
	require.Equal(t, "gpu-b010-srv[1-2]", topologies[0].Block.Blocks[0].Nodes)
}

func TestBlockTopologyYamlBlockNameSkipsUnmatchedHostname(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			"topo": {
				Plugin: topology.TopologyBlock,
				BlockName: &BlockNameConfig{
					// Matches only domain B1's nodes (Node104-106); B2's nodes
					// (Node201, Node202, Node205) don't match and must be
					// dropped without aborting the whole partition topology.
					NodeNameRegexp: `^Node1[0-9]{2}$`,
					Format:         `domain1`,
				},
				Nodes: []string{"Node[104-106]", "Node[201-202]", "Node205"},
			},
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	topologies, httpErr := nt.GetTopologies(false)
	require.Nil(t, httpErr)
	require.Len(t, topologies, 1)
	require.Len(t, topologies[0].Block.Blocks, 1)
	require.Equal(t, "domain1", topologies[0].Block.Blocks[0].Name)
	require.Equal(t, "Node[104-106]", topologies[0].Block.Blocks[0].Nodes)
}

func TestBlockTopologyYamlBlockNameAllDroppedFallsBackToFlat(t *testing.T) {
	v, _ := getBlockTestSet()
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			// Sorts before "good" so GetTopologies processes it first; if it
			// still aborted the whole loop, "good" would never be reached.
			"bad": {
				Plugin: topology.TopologyBlock,
				BlockName: &BlockNameConfig{
					// Matches none of "bad"'s nodes, so every block in this
					// partition is dropped.
					NodeNameRegexp: `^gpu-b([0-9]{3})$`,
					Format:         `block${1}`,
				},
				Nodes: []string{"Node[104-106]", "Node[201-202]", "Node205"},
			},
			"good": {
				Plugin: topology.TopologyFlat,
				Nodes:  []string{"Node104"},
			},
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	topologies, httpErr := nt.GetTopologies(false)
	require.Nil(t, httpErr)
	require.Len(t, topologies, 2)

	require.Equal(t, "bad", topologies[0].Name)
	require.True(t, topologies[0].Flat)
	require.Nil(t, topologies[0].Block)

	require.Equal(t, "good", topologies[1].Name)
	require.True(t, topologies[1].Flat)
}

func TestBlockTopologyYamlBlockNameAllDroppedFallsBackToFlatWithPaddedBlockSizes(t *testing.T) {
	// Mirrors TestToBlockTopologyAllBlocksDroppedFailsWithPaddedBlockSizes for the
	// per-partition path: complementBlocks pads with node-less placeholders when
	// BlockSizes is configured, so the Flat fallback must also check for real
	// (node-carrying) content rather than just an empty kept slice.
	domains := testDomainMap(map[string]map[string]string{
		"d1": {"h1": "I1", "h2": "I2"},
		"d2": {"h3": "I3", "h4": "I4"},
	})
	v := &topology.Graph{Domains: domains}
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			"topo": {
				Plugin:     topology.TopologyBlock,
				BlockSizes: []int{4, 8},
				BlockName: &BlockNameConfig{
					NodeNameRegexp: `^nomatch$`,
					Format:         `x`,
				},
				Nodes: []string{"h1", "h2", "h3", "h4"},
			},
		},
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.NoError(t, err)

	topologies, httpErr := nt.GetTopologies(false)
	require.Nil(t, httpErr)
	require.Len(t, topologies, 1)
	require.True(t, topologies[0].Flat)
	require.Nil(t, topologies[0].Block)
}

func TestGetNodeTopologySpecInTreeTopologyConf(t *testing.T) {
	node201Id := "Node201"
	node305Id := "Node305"
	node999Id := "Node999"
	expectedNode201Spec := `default:S1:S2`
	expectedNode305Spec := `default:S1:S3`
	expectedNode99Spec := ``

	v, _ := GetTreeTestSet(false)
	cfg := &Config{
		Plugin: topology.TopologyTree,
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.Nil(t, err)
	topologies, err := nt.GetTopologies(false)
	require.Nil(t, err)
	require.Len(t, topologies, 0)

	spec, err := nt.GetNodeTopologySpec(node201Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode201Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node305Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode305Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node999Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode99Spec, spec)
}

func TestGetNodeTopologySpecInBlockTopologyConf(t *testing.T) {
	node105Id := "Node105"
	node205Id := "Node205"
	node999Id := "Node999"
	expectedNode105Spec := `default:block001`
	expectedNode205Spec := `default:block002`
	expectedNode99Spec := ``

	v, _ := getBlockTestSet()
	cfg := &Config{
		Plugin: topology.TopologyBlock,
	}
	nt, err := NewNetworkTopology(v, cfg)
	require.Nil(t, err)
	topologies, err := nt.GetTopologies(false)
	require.Nil(t, err)
	require.Len(t, topologies, 0)

	spec, err := nt.GetNodeTopologySpec(node105Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode105Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node205Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode205Spec, spec)

	spec, err = nt.GetNodeTopologySpec(node999Id, topologies)
	require.Nil(t, err)
	require.Equal(t, expectedNode99Spec, spec)
}

// TestGetNodeTopologySpecAfterComplementPerPartition verifies that GetNodeTopologySpec
// returns block IDs that match the per-partition topology when complementing is applied.
func TestGetNodeTopologySpecAfterComplementPerPartition(t *testing.T) {
	root, _ := getBlockWithIBTestSet()
	cfg := &Config{
		Topologies: map[string]*TopologySpec{
			"topo1": {
				Plugin:     topology.TopologyBlock,
				Nodes:      []string{"Node[104-105]", "Node[201-202,205]", "Node[304]", "Node[401-403]"},
				BlockSizes: []int{2, 4, 8},
			},
		},
	}

	nt, err := NewNetworkTopology(root, cfg)
	require.Nil(t, err)

	topologies, httpErr := nt.GetTopologies(false)
	require.Nil(t, httpErr)

	// Expected mapping mirrors cluster-wide complementing but uses per-partition block names (block1..)
	cases := []struct {
		node string
		spec string
	}{
		{"Node104", "topo1:block1"},
		{"Node105", "topo1:block1"},
		{"Node201", "topo1:block3"},
		{"Node202", "topo1:block3"},
		{"Node205", "topo1:block4"},
		{"Node304", "topo1:block5"},
		{"Node401", "topo1:block7"},
		{"Node402", "topo1:block7"},
		{"Node403", "topo1:block8"},
	}

	for _, tc := range cases {
		spec, err := nt.GetNodeTopologySpec(tc.node, topologies)
		require.Nil(t, err, "node %s", tc.node)
		require.Equal(t, tc.spec, spec, "node %s", tc.node)
	}
}

// TestInitTreeNilVertexRejected verifies that a nil child is rejected during
// topology construction before any output path can dereference it.
func TestInitTreeNilVertexRejected(t *testing.T) {
	graph := &topology.Graph{
		Tiers: &topology.Vertex{
			ID: "root",
			Vertices: map[string]*topology.Vertex{
				"nil-child": nil,
			},
		},
	}

	_, err := NewNetworkTopology(graph, &Config{Plugin: topology.TopologyTree})
	require.EqualError(t, err, `vertex "root" contains nil child with key "nil-child"`)
}

// TestTreeSelfEdgeRejected verifies that a self-edge is rejected before
// topology generation can traverse it.
func TestTreeSelfEdgeRejected(t *testing.T) {
	node := &topology.Vertex{ID: "x", Name: "x"}
	sw := &topology.Vertex{ID: "x", Vertices: map[string]*topology.Vertex{"x": node}}
	root := &topology.Vertex{Vertices: map[string]*topology.Vertex{"x": sw}}
	g := &topology.Graph{Tiers: root}

	_, err := NewNetworkTopology(g, &Config{Plugin: topology.TopologyTree})
	require.EqualError(t, err, `vertex "x" contains a self-edge`)
}

// TestTreeMultiVertexCycleRejected verifies that initTree rejects an edge back
// to an already-seen vertex instead of repeatedly traversing A -> B -> A.
func TestTreeMultiVertexCycleRejected(t *testing.T) {
	a := &topology.Vertex{ID: "a", Vertices: make(map[string]*topology.Vertex)}
	b := &topology.Vertex{ID: "b", Vertices: make(map[string]*topology.Vertex)}
	a.Vertices[b.ID] = b
	b.Vertices[a.ID] = a
	root := &topology.Vertex{Vertices: map[string]*topology.Vertex{a.ID: a}}

	done := make(chan error, 1)
	go func() {
		_, err := NewNetworkTopology(&topology.Graph{Tiers: root}, &Config{Plugin: topology.TopologyTree})
		done <- err
	}()

	select {
	case err := <-done:
		require.EqualError(t, err, `vertex "a" is reachable more than once; topology must be a tree`)
	case <-time.After(5 * time.Second):
		t.Fatal("NewNetworkTopology hung: multi-vertex cycle not guarded")
	}
}
