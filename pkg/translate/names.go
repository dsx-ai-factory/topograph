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

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// Characters that break topology.conf, or that Slurm silently changes.
const confBreakingChars = " \t\n\v\f\r\x00,#[\"\\"

// Characters that break topology.yaml.
const yamlBreakingChars = " \t\n\x00,["

// Characters a switch ID cannot contain in a node topology spec, which uses colons and commas as separators.
const specBreakingChars = ":,\x00"

// Characters that end a topology.conf comment line early.
const commentBreakingChars = "\n"

// checkName rejects a value written as a switch, node or block name.
func checkName(desc, value, chars string) error {
	if i := strings.IndexAny(value, chars); i >= 0 {
		return fmt.Errorf("name cannot be represented in Slurm topology output: %s contains %q", desc, value[i])
	}
	return nil
}

// checkBlockNameFormat rejects format text that would put a breaking character into a block name.
func checkBlockNameFormat(format, chars, destination string) error {
	if i := strings.IndexAny(format, chars); i >= 0 {
		return fmt.Errorf("blockName.format %q contains %q, which %s cannot represent", format, format[i], destination)
	}
	return nil
}

// checkSpecBlockNameFormats rejects blockName.format text that would break a node topology spec.
func (nt *NetworkTopology) checkSpecBlockNameFormats() error {
	if nt.config.BlockName != nil {
		if err := checkBlockNameFormat(nt.config.BlockName.Format, specBreakingChars, "node topology specs"); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(nt.config.Topologies)) {
		if spec := nt.config.Topologies[name]; spec.BlockName != nil {
			if err := checkBlockNameFormat(spec.BlockName.Format, specBreakingChars, "node topology specs"); err != nil {
				return fmt.Errorf("topology %q: %v", name, err)
			}
		}
	}
	return nil
}

// skipNodeName reports whether a node name has a character Slurm cannot read in the topology output, and logs the skip.
func (nt *NetworkTopology) skipNodeName(nodeName string) bool {
	chars := confBreakingChars
	if len(nt.config.Topologies) != 0 {
		chars = yamlBreakingChars
	}
	if i := strings.IndexAny(nodeName, chars); i >= 0 {
		klog.Warningf("Skipping node %q: Slurm cannot read a node name containing %q", nodeName, nodeName[i])
		return true
	}
	return false
}

// blockNameBreakingChars returns the characters a block name cannot contain in an output.
func blockNameBreakingChars(outputChars string, dynamicNodes bool) string {
	if dynamicNodes {
		// The block name goes into every node topology spec.
		return outputChars + specBreakingChars
	}
	return outputChars
}

// checkBlockNames rejects a block whose name or domain the output cannot represent.
func checkBlockNames(blockName string, block *blockInfo, blockNameChars, domainChars string) error {
	if err := checkName(fmt.Sprintf("block name %q", blockName), blockName, blockNameChars); err != nil {
		return err
	}
	return checkName(fmt.Sprintf("domain or sub-domain name %q of block %q", block.name, blockName), block.name, domainChars)
}

// dropUnreadableSwitches records each switch whose name or ID Slurm cannot read in the tree output.
// The tree output leaves out a recorded switch and everything below it.
func (nt *NetworkTopology) dropUnreadableSwitches(skeletonOnly, dynamicNodes bool) {
	nt.droppedSwitches = make(map[string]bool)
	nt.droppedNodes = make(map[string]bool)
	topLevel := nt.tree[""]
	queue := slices.Clone(topLevel)
	visited := make(map[string]bool)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if visited[id] {
			continue
		}
		visited[id] = true
		v := nt.vertices[id]
		if v == nil || len(v.Vertices) == 0 {
			// A node, or a missing vertex that the tree writer reports.
			continue
		}
		// Skeleton output writes only the top-level switches.
		written := !skeletonOnly || slices.Contains(topLevel, id)
		if err := nt.checkSwitchNames(v, written, dynamicNodes); err != nil {
			klog.Warningf("Skipping switch %q and everything below it: %v", id, err)
			nt.droppedSwitches[id] = true
			continue
		}
		queue = append(queue, nt.tree[id]...)
	}
	// Record the nodes below each dropped switch.
	for name, info := range nt.nodeInfo {
		if slices.ContainsFunc(info.switches, func(id string) bool { return nt.droppedSwitches[id] }) {
			nt.droppedNodes[name] = true
		}
	}
}

// checkSwitchNames rejects a switch whose name or ID the tree output or the node topology specs cannot represent.
func (nt *NetworkTopology) checkSwitchNames(v *topology.Vertex, written, dynamicNodes bool) error {
	if written {
		switch {
		case len(nt.config.Topologies) != 0:
			// topology.yaml writes the switch ID.
			if err := checkName(fmt.Sprintf("switch ID %q", v.ID), v.ID, yamlBreakingChars); err != nil {
				return err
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
			if err := checkName(fmt.Sprintf("switch ID %q (name %q)", v.ID, v.Name), v.ID, commentBreakingChars); err != nil {
				return err
			}
		}
	}
	if dynamicNodes {
		// Node topology specs list the switch IDs above each node.
		return checkName(fmt.Sprintf("switch ID %q in node topology specs", v.ID), v.ID, specBreakingChars)
	}
	return nil
}
