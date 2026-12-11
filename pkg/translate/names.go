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
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/cluset"
)

// Characters that break topology.conf, or that Slurm silently changes.
const confBreakingChars = " \t\n\v\f\r\x00,#[\"\\"

// Characters that break topology.yaml.
const yamlBreakingChars = " \t\n\x00,["

// Characters a switch ID cannot contain in a node topology spec, which uses colons and commas as separators.
const specBreakingChars = ":,\x00"

// checkName rejects a value written as a switch, node or block name.
func checkName(desc, value, chars string) error {
	if i := strings.IndexAny(value, chars); i >= 0 {
		return fmt.Errorf("name cannot be represented in Slurm topology output: %s contains %q", desc, value[i])
	}
	return nil
}

// checkComment rejects a value that would end a comment line early.
func checkComment(desc, value string) error {
	if strings.Contains(value, "\n") {
		return fmt.Errorf("name cannot be represented in Slurm topology output: %s contains %q", desc, '\n')
	}
	return nil
}

// checkSpecID rejects a switch ID that would break a node topology spec.
func checkSpecID(id string) error {
	return checkName(fmt.Sprintf("switch ID %q in node topology specs", id), id, specBreakingChars)
}

// checkSpecBlockName rejects a block name that would break a node topology spec.
func checkSpecBlockName(name string) error {
	return checkName(fmt.Sprintf("block name %q in node topology specs", name), name, specBreakingChars)
}

// validateSpecIDs checks the switch IDs written to node topology specs by topology/tree.
func (nt *NetworkTopology) validateSpecIDs() error {
	for _, id := range slices.Sorted(maps.Keys(nt.vertices)) {
		if id == "" || len(nt.vertices[id].Vertices) == 0 {
			continue
		}
		if err := checkSpecID(id); err != nil {
			return err
		}
	}
	return nil
}

// checkBlockNameFormat rejects format text that would put a breaking character into a block name.
func checkBlockNameFormat(format string, perPartition bool) error {
	chars, file := confBreakingChars, "topology.conf"
	if perPartition {
		chars, file = yamlBreakingChars, "topology.yaml"
	}
	if i := strings.IndexAny(format, chars); i >= 0 {
		return fmt.Errorf("blockName.format %q contains %q, which %s cannot represent", format, format[i], file)
	}
	return nil
}

// checkSpecBlockNameFormats rejects blockName.format text that would break a node topology spec.
func (nt *NetworkTopology) checkSpecBlockNameFormats() error {
	if nt.config.BlockName != nil {
		if err := checkSpecBlockNameFormat(nt.config.BlockName.Format); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(nt.config.Topologies)) {
		if spec := nt.config.Topologies[name]; spec.BlockName != nil {
			if err := checkSpecBlockNameFormat(spec.BlockName.Format); err != nil {
				return fmt.Errorf("topology %q: %v", name, err)
			}
		}
	}
	return nil
}

func checkSpecBlockNameFormat(format string) error {
	if i := strings.IndexAny(format, specBreakingChars); i >= 0 {
		return fmt.Errorf("blockName.format %q contains %q, which node topology specs cannot represent", format, format[i])
	}
	return nil
}

// validateTreeNames checks the switch and node names written to topology.conf by topology/tree.
func (nt *NetworkTopology) validateTreeNames(skeletonOnly, dynamicNodes bool) error {
	ids := slices.Sorted(maps.Keys(nt.vertices))
	if skeletonOnly {
		ids = nt.tree[""]
	}
	for _, id := range ids {
		v := nt.vertices[id]
		switch {
		case id == "":
			// The tree root is never written.
		case len(v.Vertices) == 0:
			if !skeletonOnly {
				if err := checkName(fmt.Sprintf("node name %q", v.Name), v.Name, confBreakingChars); err != nil {
					return err
				}
			}
		case v.Name == "":
			if err := checkName(fmt.Sprintf("switch ID %q", v.ID), v.ID, confBreakingChars); err != nil {
				return err
			}
		default:
			if err := checkName(fmt.Sprintf("switch name %q (ID %q)", v.Name, v.ID), v.Name, confBreakingChars); err != nil {
				return err
			}
			// In topology.conf a named switch shows its ID only in the comment line.
			if err := checkComment(fmt.Sprintf("switch ID %q (name %q)", v.ID, v.Name), v.ID); err != nil {
				return err
			}
		}
	}
	if dynamicNodes {
		return nt.validateSpecIDs()
	}
	return nil
}

// validateBlocks checks the names topology.conf and its node topology specs write for each block it keeps.
func validateBlocks(blocks []*blockInfo, skeletonOnly, dynamicNodes bool) error {
	for _, bInfo := range blocks {
		// In topology.conf the domain or sub-domain name appears only in the block comment line.
		if err := checkComment(fmt.Sprintf("domain or sub-domain name %q of block %q", bInfo.name, bInfo.id), bInfo.name); err != nil {
			return err
		}
		if err := checkName(fmt.Sprintf("block name %q", bInfo.id), bInfo.id, confBreakingChars); err != nil {
			return err
		}
		if dynamicNodes {
			if err := checkSpecBlockName(bInfo.id); err != nil {
				return err
			}
		}
		if skeletonOnly {
			continue
		}
		for _, nodeName := range bInfo.nodes {
			if err := checkName(fmt.Sprintf("node name %q in block %q", nodeName, bInfo.id), nodeName, confBreakingChars); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateYamlNames checks the node, switch and block names written to topology.yaml and its node topology specs.
func (nt *NetworkTopology) validateYamlNames(topologies []*TopologyUnit, skeletonOnly, dynamicNodes bool) error {
	for _, topologyUnit := range topologies {
		if !skeletonOnly {
			for _, nodeName := range nt.writtenNodes(topologyUnit) {
				if err := checkName(fmt.Sprintf("node name %q", nodeName), nodeName, yamlBreakingChars); err != nil {
					return err
				}
			}
		}
		if topologyUnit.Block != nil {
			for _, block := range topologyUnit.Block.Blocks {
				if err := checkName(fmt.Sprintf("block name %q", block.Name), block.Name, yamlBreakingChars); err != nil {
					return err
				}
				if dynamicNodes {
					if err := checkSpecBlockName(block.Name); err != nil {
						return err
					}
				}
			}
		}
		if topologyUnit.Tree != nil {
			for _, sw := range topologyUnit.Tree.Switches {
				if !skeletonOnly || topologyUnit.Tree.topLevel[sw.Name] {
					if err := checkName(fmt.Sprintf("switch ID %q", sw.Name), sw.Name, yamlBreakingChars); err != nil {
						return err
					}
				}
				if dynamicNodes {
					if err := checkSpecID(sw.Name); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// writtenNodes returns the node names that topology.yaml lists for a topology.
func (nt *NetworkTopology) writtenNodes(topologyUnit *TopologyUnit) []string {
	switch {
	case topologyUnit.Block != nil:
		return slices.Sorted(maps.Keys(topologyUnit.Block.parents))
	case topologyUnit.Tree != nil:
		return nt.partitionNodes(topologyUnit.Name)
	}
	return nil
}

// partitionNodes returns the node names of a topology that the provider knows.
func (nt *NetworkTopology) partitionNodes(topologyName string) []string {
	// GetTopologies already reported any expansion error.
	nodeNames, _ := cluset.ExpandWithLimit(nt.config.Topologies[topologyName].Nodes)
	known := make([]string, 0, len(nodeNames))
	for _, nodeName := range nodeNames {
		if _, ok := nt.nodeInfo[nodeName]; ok {
			known = append(known, nodeName)
		}
	}
	return known
}
