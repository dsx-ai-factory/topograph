// SPDX-FileCopyrightText: Copyright (c) 2025 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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
	"cmp"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/cluset"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
	"go.yaml.in/yaml/v3"
	"k8s.io/klog/v2"
)

type TopologyUnit struct {
	Name    string     `yaml:"topology"`
	Default bool       `yaml:"cluster_default"`
	Flat    bool       `yaml:"flat,omitempty"`
	Tree    *TreeTopo  `yaml:"tree,omitempty"`
	Block   *BlockTopo `yaml:"block,omitempty"`
}

type TreeTopo struct {
	Switches []*Switch           `yaml:"switches"`
	parents  map[string][]string `yaml:"-"`
	// topLevel holds the switch IDs directly under the tree root, i.e. the
	// top-level tier after trim-tiers has already been applied upstream.
	topLevel map[string]bool `yaml:"-"`
}

type Switch struct {
	Name     string `yaml:"switch"`
	Children string `yaml:"children,omitempty"`
	Nodes    string `yaml:"nodes,omitempty"`
}

type BlockTopo struct {
	BlockSizes []int             `yaml:"block_sizes"`
	Blocks     []*Block          `yaml:"blocks"`
	parents    map[string]string `yaml:"-"`
}

type Block struct {
	Name  string `yaml:"block"`
	Nodes string `yaml:"nodes,omitempty"`
}

func copySkeleton(topologies []*TopologyUnit) []*TopologyUnit {
	replicas := make([]*TopologyUnit, len(topologies))
	for i, tu := range topologies {
		replica := *tu
		replicas[i] = &replica
		if tu.Tree != nil {
			replica.Tree = &TreeTopo{}
			for _, sw := range tu.Tree.Switches {
				// Skeleton-only output keeps only the top-level switches,
				// declared by name alone.
				if !tu.Tree.topLevel[sw.Name] {
					continue
				}
				replica.Tree.Switches = append(replica.Tree.Switches, &Switch{
					Name: sw.Name,
				})
			}
		}

		if tu.Block != nil {
			replica.Block = &BlockTopo{
				BlockSizes: slices.Clone(tu.Block.BlockSizes),
			}
			for _, b := range tu.Block.Blocks {
				replica.Block.Blocks = append(replica.Block.Blocks, &Block{
					Name: b.Name,
				})
			}
		}
	}
	return replicas
}

// GetTopologies returns a list of TopologyUnit for all topologies defined in the config, ordered by topology name.
func (nt *NetworkTopology) GetTopologies(dynamicNodes bool) ([]*TopologyUnit, *httperr.Error) {
	topoNames := slices.Sorted(maps.Keys(nt.config.Topologies))

	topologies := make([]*TopologyUnit, 0, len(topoNames))
	for _, topoName := range topoNames {
		topoSpec := nt.config.Topologies[topoName]
		switch topoSpec.Plugin {
		case topology.TopologyTree:
			tu, err := nt.getTreeTopologyUnit(topoName, topoSpec)
			if err != nil {
				return topologies, httperr.NewError(http.StatusBadRequest, fmt.Sprintf("topology %q: %v", topoName, err))
			}
			topologies = append(topologies, tu)
		case topology.TopologyBlock:
			tu, err := nt.getBlockTopologyUnit(topoName, topoSpec, dynamicNodes)
			if err != nil {
				return topologies, httperr.NewError(http.StatusBadRequest, fmt.Sprintf("topology %q: %v", topoName, err))
			}
			topologies = append(topologies, tu)
		case topology.TopologyFlat:
			topologies = append(topologies, &TopologyUnit{
				Name:    topoName,
				Flat:    true,
				Default: topoSpec.ClusterDefault,
			})
		default:
			return topologies, httperr.NewError(http.StatusBadRequest, fmt.Sprintf("unsupported topology plugin %q", topoSpec.Plugin))
		}
	}

	return topologies, nil
}

// toYamlTopology generates SLURM cluster topology config in YAML format
func (nt *NetworkTopology) toYamlTopology(wr io.Writer, topologies []*TopologyUnit, skeletonOnly bool) *httperr.Error {

	//Copy only the skeleton (topology structure without node names) if skeletonOnly is true,
	srcForGeneration := topologies
	if skeletonOnly {
		srcForGeneration = copySkeleton(topologies)
	}

	data, err := yaml.Marshal(srcForGeneration)
	if err != nil {
		return httperr.NewError(http.StatusInternalServerError, err.Error())
	}

	if _, err = wr.Write(data); err != nil {
		return httperr.NewError(http.StatusInternalServerError, err.Error())
	}

	return nil
}

func (nt *NetworkTopology) getBlockTopologyUnit(topoName string, topoSpec *TopologySpec, dynamicNodes bool) (*TopologyUnit, error) {
	// populate map [block indx : blockInfo]
	nodeNames, err := cluset.ExpandWithLimit(topoSpec.Nodes)
	if err != nil {
		return nil, fmt.Errorf("nodes expansion failed for topology %q: %w", topoName, err)
	}
	blockMap := make(map[int]*blockInfo)
	for _, nodeName := range nodeNames {
		info, ok := nt.nodeInfo[nodeName]
		if !ok {
			klog.Warningf("Omitting node %q from partition topology %q: missing node data", nodeName, topoName)
			continue
		}
		if info.blockIndx == nil {
			klog.Warningf("Omitting node %q from partition topology %q: missing block index", nodeName, topoName)
			continue
		}
		indx := *info.blockIndx
		bInfo, ok := blockMap[indx]
		if !ok {
			name := ""
			if indx < len(nt.blocks) {
				name = nt.blocks[indx].name
			}
			blockMap[indx] = &blockInfo{
				indx:  indx,
				name:  name,
				nodes: []string{nodeName},
			}
		} else {
			bInfo.nodes = append(bInfo.nodes, nodeName)
		}
	}

	tu := &TopologyUnit{
		Name:    topoName,
		Default: topoSpec.ClusterDefault,
	}

	if nBlocks := len(blockMap); nBlocks == 0 {
		tu.Flat = true
	} else {
		// sort blockInfo by block index
		bInfos := slices.SortedFunc(maps.Values(blockMap), func(a, b *blockInfo) int {
			return cmp.Compare(a.indx, b.indx)
		})

		formatter := compileBlockNameFormatter(topoSpec.BlockName)
		var effectiveBlockSizes []int
		var complemented bool
		bInfos, effectiveBlockSizes, complemented = nt.complementBlocks(bInfos, topoSpec.BlockSizes, formatter)
		for indx, bInfo := range bInfos {
			bInfo.id = fmt.Sprintf("block%d", indx+1)
		}

		blockNameChars := blockNameBreakingChars(yamlBreakingChars, dynamicNodes)
		// populate block topology units ordered by block indices, or by
		// formatted block name when blockName is set.
		// topology.yaml does not write the domain or sub-domain name.
		kept, blockNames, _, err := formatBlockNames(bInfos, formatter, blockNameChars, "")
		if err != nil {
			return nil, err
		}
		if formatter != nil && !complemented {
			sortBlocksByFormattedName(kept, blockNames)
		}

		if anyBlockHasNodes(bInfos) && !anyBlockHasNodes(kept) {
			// All real blocks were dropped by formatBlockNames (node-less placeholders, if any, survived);
			// fall back to Flat instead of erroring out of getBlockSizes below.
			klog.Warningf("topology %q: falling back to flat topology because all blocks were dropped due to blockName formatting failures or names Slurm cannot read", topoName)
			tu.Flat = true
			return tu, nil
		}
		bInfos = kept

		blocks := make([]*Block, 0, len(bInfos))
		parents := make(map[string]string)
		for indx, bInfo := range bInfos {
			blockName := blockNames[indx]
			block := &Block{Name: blockName}
			if len(bInfo.nodes) != 0 {
				block.Nodes = strings.Join(cluset.Compact(bInfo.nodes), ",")
			}
			blocks = append(blocks, block)

			for _, nodeName := range bInfo.nodes {
				parents[nodeName] = blockName
			}
		}

		blockSizes, err := getBlockSizes(bInfos, effectiveBlockSizes)
		if err != nil {
			return nil, err
		}
		tu.Block = &BlockTopo{
			BlockSizes: blockSizes,
			Blocks:     blocks,
			parents:    parents,
		}
	}
	return tu, nil
}

func (nt *NetworkTopology) getTreeTopologyUnit(topoName string, topoSpec *TopologySpec) (*TopologyUnit, error) {
	tu := &TopologyUnit{
		Name:    topoName,
		Default: topoSpec.ClusterDefault,
	}

	// get participating node name and corresponding instance IDs
	nodeNames, err := cluset.ExpandWithLimit(topoSpec.Nodes)
	if err != nil {
		return nil, fmt.Errorf("nodes expansion failed for topology %q: %w", topoName, err)
	}
	nodeSelector := newSelector(nodeNames)
	nodeIDs := make([]string, 0, len(nodeNames))
	for _, nodeName := range nodeNames {
		if info, ok := nt.nodeInfo[nodeName]; !ok {
			klog.Warningf("Omitting node %q from partition topology %q: missing instance ID", nodeName, topoName)
			delete(nodeSelector, nodeName)
		} else if nt.droppedNodes[nodeName] {
			delete(nodeSelector, nodeName)
		} else {
			nodeIDs = append(nodeIDs, info.instanceID)
		}
	}
	// get partial tree for switches
	tree := nt.getPartitionTree(nodeIDs)
	if len(tree) == 0 {
		tu.Flat = true
	} else {
		tu.Tree = &TreeTopo{Switches: []*Switch{}, parents: make(map[string][]string), topLevel: make(map[string]bool)}

		visited := make(map[string]bool)
		queue := []string{""}
		for len(queue) > 0 {
			switchID := queue[0]
			queue = queue[1:]
			if visited[switchID] {
				continue
			}
			visited[switchID] = true
			connects, ok := tree[switchID]
			if !ok {
				// ignore the leaves (nodes)
				continue
			}
			if len(switchID) == 0 {
				// connects are the switch IDs directly under the root, i.e. the
				// top-level tier.
				for _, id := range connects {
					tu.Tree.topLevel[id] = true
				}
			}
			if len(switchID) != 0 {
				v := nt.vertices[switchID]
				sw := &Switch{Name: v.ID}
				childen := []string{}
				leaves := []string{}
				switchSelector := newSelector(connects)
				for _, w := range v.Vertices {
					key := w.ID
					if len(w.Vertices) == 0 {
						key = w.Name
						if nodeSelector[w.Name] {
							leaves = append(leaves, w.Name)
						}
					} else {
						if switchSelector[w.ID] {
							childen = append(childen, w.ID)
						}
					}
					// record parent switch for each child for later use in generating topology spec for each node
					tu.Tree.parents[key] = append([]string{}, tu.Tree.parents[v.ID]...)
					tu.Tree.parents[key] = append(tu.Tree.parents[key], v.ID)
				}
				if len(childen) != 0 || len(leaves) != 0 {
					if len(childen) != 0 {
						sw.Children = strings.Join(cluset.Compact(childen), ",")
					}
					if len(leaves) != 0 {
						sw.Nodes = strings.Join(cluset.Compact(leaves), ",")
					}
					tu.Tree.Switches = append(tu.Tree.Switches, sw)
				}
			}
			queue = append(queue, connects...)
		}
	}
	return tu, nil
}

func (nt *NetworkTopology) getPartitionTree(nodes []string) map[string][]string {
	leaves := make(map[string]bool)
	for _, node := range nodes {
		leaves[node] = true
	}
	return nt.buildSubTree(nt.findRequiredNodes(leaves))
}

// Find all nodes in the path to any target leaf
func (nt *NetworkTopology) findRequiredNodes(leaves map[string]bool) map[string]bool {
	required := make(map[string]bool)

	var dfs func(node string) bool
	dfs = func(node string) bool {
		var keep bool
		if leaves[node] {
			keep = true
		}
		for _, child := range nt.tree[node] {
			if dfs(child) {
				keep = true
			}
		}
		if keep {
			required[node] = true
		}
		return keep
	}
	dfs("")
	return required
}

// Build pruned tree
func (nt *NetworkTopology) buildSubTree(required map[string]bool) map[string][]string {
	subtree := make(map[string][]string)
	for parent, children := range nt.tree {
		if required[parent] {
			for _, child := range children {
				if required[child] {
					subtree[parent] = append(subtree[parent], child)
				}
			}
		}
	}
	return subtree
}

type selector map[string]bool

func newSelector(slice []string) selector {
	s := make(map[string]bool)
	for _, v := range slice {
		s[v] = true
	}
	return s
}

func getTopologySpec(node string, topologies []*TopologyUnit) (string, *httperr.Error) {

	buf := &bytes.Buffer{}
	for _, tu := range topologies {
		parent := ""
		if tu.Tree != nil {
			if switches, exists := tu.Tree.parents[node]; exists {
				parent = strings.Join(switches, ":")
			}
		} else if tu.Block != nil {
			if block, exists := tu.Block.parents[node]; exists {
				parent = block
			}
		}

		if len(parent) == 0 {
			continue
		}

		if buf.Len() != 0 {
			if _, err := fmt.Fprint(buf, ","); err != nil {
				return "", httperr.NewError(http.StatusInternalServerError, err.Error())
			}
		}

		if _, err := fmt.Fprintf(buf, "%s:%s", tu.Name, parent); err != nil {
			return "", httperr.NewError(http.StatusInternalServerError, err.Error())
		}
	}
	return buf.String(), nil
}
