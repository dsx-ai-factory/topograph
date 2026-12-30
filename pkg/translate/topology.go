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
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type Config struct {
	Plugin     string // topology plugin (cluster-wide)
	BlockSizes []int
	BlockName  *BlockNameConfig
	Topologies map[string]*TopologySpec // per-partiton topology settings
}

// TopologySpec define topology for a partition
type TopologySpec struct {
	Plugin         string
	BlockSizes     []int
	BlockName      *BlockNameConfig
	ClusterDefault bool
	Nodes          []string
}

type BlockNameConfig struct {
	NodeNameRegexp string `mapstructure:"nodeNameRegexp"`
	Format         string `mapstructure:"format"`
	compiledRegexp *regexp.Regexp
}

type blockNameFormatter struct {
	re     *regexp.Regexp
	format string
}

func compileBlockNameFormatter(config *BlockNameConfig) *blockNameFormatter {
	if config == nil {
		return nil
	}
	return &blockNameFormatter{
		re:     config.compiledRegexp,
		format: config.Format,
	}
}

func blockDescription(id, domain string) string {
	description := fmt.Sprintf("block %q", id)
	if domain != "" {
		description += fmt.Sprintf(" (domain %q)", domain)
	}
	return description
}

func (f *blockNameFormatter) formatBlockName(defaultName, domainName string, nodes []string) (string, error) {
	if f == nil || len(nodes) == 0 {
		return defaultName, nil
	}

	description := blockDescription(defaultName, domainName)
	var blockName string
	for _, node := range nodes {
		match := f.re.FindStringSubmatchIndex(node)
		if match == nil {
			return "", fmt.Errorf("node %q in %s does not match nodeNameRegexp %q", node, description, f.re.String())
		}

		nodeBlockName := string(f.re.ExpandString(nil, f.format, node, match))
		if nodeBlockName == "" {
			return "", fmt.Errorf("blockName format %q produces an empty name for node %q in %s", f.format, node, description)
		}
		if blockName == "" {
			blockName = nodeBlockName
		} else if nodeBlockName != blockName {
			return "", fmt.Errorf(
				"nodes in %s produce different block names %q and %q",
				description,
				blockName,
				nodeBlockName,
			)
		}
	}
	return blockName, nil
}

// formatBlockNames formats a name for every block. A block whose nodes disagree on
// the derived name, whose hostname doesn't match nodeNameRegexp, whose format
// produces an empty name, or whose name or domain the output cannot represent is
// skipped. Each skip is logged as a warning and does not abort naming for the
// remaining blocks. Two different node-carrying blocks producing the same formatted
// name is still a hard error, since it's ambiguous which one is misconfigured.
//
// Node-less padding placeholders carry an internal sequential default name, so a
// collision involving a placeholder is resolved by renaming the placeholder to the
// next free name instead of failing generation. The formatted names of
// node-carrying blocks are reserved up front so the resolution does not depend on
// slot order: a placeholder never takes a real block's name, whether it is
// emitted before or after it.
func formatBlockNames(blocks []*blockInfo, formatter *blockNameFormatter, blockNameChars, domainChars string) (kept []*blockInfo, names []string, dropped []*blockInfo, err error) {
	type result struct {
		name string
		err  error
	}
	results := make(map[*blockInfo]result, len(blocks))
	seen := make(map[string]string, len(blocks))

	for _, block := range blocks {
		name, formatErr := formatter.formatBlockName(block.id, block.name, block.nodes)
		if formatErr == nil {
			formatErr = checkBlockNames(name, block, blockNameChars, domainChars)
		}
		results[block] = result{name: name, err: formatErr}
		if formatErr != nil || len(block.nodes) == 0 {
			continue
		}
		if previousBlock, ok := seen[name]; ok {
			return nil, nil, nil, fmt.Errorf("blocks %q and %q produce duplicate block name %q", previousBlock, block.id, name)
		}
		seen[name] = block.id
	}

	kept = make([]*blockInfo, 0, len(blocks))
	names = make([]string, 0, len(blocks))
	dropped = make([]*blockInfo, 0)
	for _, block := range blocks {
		res := results[block]
		if res.err != nil {
			klog.Warningf("skipping %s: %v", blockDescription(block.id, block.name), res.err)
			dropped = append(dropped, block)
			continue
		}
		name := res.name
		if len(block.nodes) == 0 {
			name = freeBlockName(name, seen)
		}
		seen[name] = block.id
		kept = append(kept, block)
		names = append(names, name)
	}
	return kept, names, dropped, nil
}

// freeBlockName returns name when unused, otherwise the next free name in the
// same style: the trailing number is incremented with its width preserved, or a
// counter is appended when the name ends in no digits.
func freeBlockName(name string, seen map[string]string) string {
	if _, taken := seen[name]; !taken {
		return name
	}
	i := len(name)
	for i > 0 && name[i-1] >= '0' && name[i-1] <= '9' {
		i--
	}
	prefix, digits := name[:i], name[i:]
	n, err := strconv.Atoi(digits)
	if digits == "" || err != nil {
		for n := 2; ; n++ {
			candidate := fmt.Sprintf("%s%d", name, n)
			if _, taken := seen[candidate]; !taken {
				return candidate
			}
		}
	}
	for {
		n++
		candidate := fmt.Sprintf("%s%0*d", prefix, len(digits), n)
		if _, taken := seen[candidate]; !taken {
			return candidate
		}
	}
}

// compareNatural compares two strings byte by byte, except that maximal digit
// runs compare by numeric value, so "rack2" sorts before "rack10". Digit runs
// of equal numeric value (such as "01" and "1") fall through to a plain string
// comparison, keeping the ordering total and deterministic.
func compareNatural(a, b string) int {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if isASCIIDigit(a[i]) && isASCIIDigit(b[j]) {
			iEnd, jEnd := i, j
			for iEnd < len(a) && isASCIIDigit(a[iEnd]) {
				iEnd++
			}
			for jEnd < len(b) && isASCIIDigit(b[jEnd]) {
				jEnd++
			}
			if c := compareDigitRuns(a[i:iEnd], b[j:jEnd]); c != 0 {
				return c
			}
			i, j = iEnd, jEnd
			continue
		}
		if a[i] != b[j] {
			if a[i] < b[j] {
				return -1
			}
			return 1
		}
		i++
		j++
	}
	switch {
	case i < len(a):
		return 1
	case j < len(b):
		return -1
	default:
		return strings.Compare(a, b)
	}
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// compareDigitRuns compares two digit runs by numeric value without parsing
// integers: leading zeros are stripped, the longer significant run is larger,
// and equal-length runs compare lexicographically.
func compareDigitRuns(a, b string) int {
	aSig := strings.TrimLeft(a, "0")
	bSig := strings.TrimLeft(b, "0")
	if len(aSig) != len(bSig) {
		if len(aSig) < len(bSig) {
			return -1
		}
		return 1
	}
	return strings.Compare(aSig, bSig)
}

// sortBlocksByFormattedName orders blocks and their formatted names by block
// name for the non-complemented path (when complementBlocks runs, ordering is
// applied at the domain/sub-domain tree level instead so padding placeholders
// keep their aligned positions). Node-less blocks, if any, sort after
// node-carrying blocks.
func sortBlocksByFormattedName(blocks []*blockInfo, names []string) {
	type namedBlock struct {
		block *blockInfo
		name  string
	}
	paired := make([]namedBlock, len(blocks))
	for i := range blocks {
		paired[i] = namedBlock{block: blocks[i], name: names[i]}
	}
	slices.SortStableFunc(paired, func(a, b namedBlock) int {
		aEmpty := len(a.block.nodes) == 0
		bEmpty := len(b.block.nodes) == 0
		if aEmpty != bEmpty {
			if aEmpty {
				return 1
			}
			return -1
		}
		return compareNatural(a.name, b.name)
	})
	for i := range paired {
		blocks[i] = paired[i].block
		names[i] = paired[i].name
	}
}

type NetworkTopology struct {
	config          *Config
	tree            map[string][]string         // adjacency list
	domains         topology.DomainMap          // accelerator domains from provider graph
	blocks          []*blockInfo                // blocks
	vertices        map[string]*topology.Vertex // object ID to Vertex map
	nodeInfo        map[string]*nodeInfo        // node name to nodeInfo map
	droppedSwitches map[string]bool             // switch IDs the tree output leaves out
	droppedNodes    map[string]bool             // node names below a dropped switch
}

type blockInfo struct {
	id    string
	name  string
	indx  int
	nodes []string
}

type nodeInfo struct {
	instanceID string
	blockID    string
	blockIndx  *int
	switches   []string
}

func (cfg *Config) Validate(graph *topology.Graph) error {
	if cfg.BlockName != nil && cfg.Plugin != topology.TopologyBlock {
		return fmt.Errorf("blockName is only supported with plugin %q", topology.TopologyBlock)
	}
	if err := ValidateBlockNameConfig(cfg.BlockName); err != nil {
		return err
	}
	if cfg.BlockName != nil {
		if err := checkBlockNameFormat(cfg.BlockName.Format, confBreakingChars, "topology.conf"); err != nil {
			return err
		}
	}
	if len(cfg.Topologies) != 0 { // per-partition topology
		if len(cfg.Plugin) != 0 {
			return fmt.Errorf("plugin and topologies parameters are mutually exclusive")
		}
		for topo, spec := range cfg.Topologies {
			if spec.BlockName != nil && spec.Plugin != topology.TopologyBlock {
				return fmt.Errorf("topology %q: blockName is only supported with plugin %q", topo, topology.TopologyBlock)
			}
			if err := ValidateBlockNameConfig(spec.BlockName); err != nil {
				return fmt.Errorf("topology %q: %v", topo, err)
			}
			if spec.BlockName != nil {
				if err := checkBlockNameFormat(spec.BlockName.Format, yamlBreakingChars, "topology.yaml"); err != nil {
					return fmt.Errorf("topology %q: %v", topo, err)
				}
			}
			switch spec.Plugin {
			case topology.TopologyTree:
				if graph == nil || graph.Tiers == nil {
					return fmt.Errorf("missing tree topology for topology %q", topo)
				}
			case topology.TopologyBlock:
				if graph == nil || graph.Domains == nil {
					return fmt.Errorf("missing block topology for topology %q", topo)
				}
				if len(graph.Domains) == 0 {
					return fmt.Errorf("block topology for topology %q contains no accelerator domains", topo)
				}
			case topology.TopologyFlat:
				// nop
			default:
				return fmt.Errorf("unsupported topology plugin %q for topology %q", spec.Plugin, topo)
			}
			if len(spec.Nodes) == 0 && spec.Plugin != topology.TopologyFlat {
				return fmt.Errorf("topology %q specifies no nodes", topo)
			}
		}
	} else { // cluster-wide topology
		switch cfg.Plugin {
		case topology.TopologyTree:
			if graph == nil || graph.Tiers == nil {
				return fmt.Errorf("missing tree topology")
			}
		case topology.TopologyBlock:
			if graph == nil || graph.Domains == nil {
				return fmt.Errorf("missing block topology")
			}
			if len(graph.Domains) == 0 {
				return fmt.Errorf("block topology contains no accelerator domains")
			}
		default:
			return fmt.Errorf("unsupported topology plugin %q", cfg.Plugin)
		}
	}
	return nil
}

func ValidateBlockNameConfig(config *BlockNameConfig) error {
	if config == nil {
		return nil
	}
	if config.NodeNameRegexp == "" {
		return fmt.Errorf("blockName.nodeNameRegexp must not be empty")
	}
	if config.Format == "" {
		return fmt.Errorf("blockName.format must not be empty")
	}
	if config.compiledRegexp != nil && config.compiledRegexp.String() == config.NodeNameRegexp {
		return nil
	}
	compiled, err := regexp.Compile(config.NodeNameRegexp)
	if err != nil {
		config.compiledRegexp = nil
		return fmt.Errorf("invalid blockName.nodeNameRegexp %q: %v", config.NodeNameRegexp, err)
	}
	config.compiledRegexp = compiled
	return nil
}

func NewNetworkTopology(graph *topology.Graph, cfg *Config) (*NetworkTopology, error) {
	if err := cfg.Validate(graph); err != nil {
		return nil, err
	}

	nt := &NetworkTopology{
		config:   cfg,
		tree:     make(map[string][]string),
		vertices: make(map[string]*topology.Vertex),
		nodeInfo: make(map[string]*nodeInfo),
	}

	if err := nt.initTree(graph); err != nil {
		return nil, err
	}
	nt.initBlocks(graph)

	return nt, nil
}

func (nt *NetworkTopology) initTree(graph *topology.Graph) error {
	if graph == nil || graph.Tiers == nil {
		return nil
	}

	parentMap := make(map[string][]string)
	seen := map[string]bool{graph.Tiers.ID: true}
	queue := []*topology.Vertex{graph.Tiers}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		_, ok := nt.tree[v.ID]
		if !ok {
			nt.tree[v.ID] = []string{}
			nt.vertices[v.ID] = v
			if len(v.Vertices) == 0 && !nt.skipNodeName(v.Name) {
				nt.nodeInfo[v.Name] = &nodeInfo{instanceID: v.ID, switches: parentMap[v.ID]}
				klog.V(4).InfoS("initTree: adding nodeInfo", "name", v.Name, "instanceID", v.ID, "switches", parentMap[v.ID])
			}
		}
		for id, w := range v.Vertices {
			if w == nil {
				return fmt.Errorf("vertex %q contains nil child with key %q", v.ID, id)
			}
			if id == v.ID || w.ID == v.ID {
				return fmt.Errorf("vertex %q contains a self-edge", v.ID)
			}
			if seen[w.ID] {
				return fmt.Errorf("vertex %q is reachable more than once; topology must be a tree", w.ID)
			}
			seen[w.ID] = true
			if len(v.ID) != 0 {
				parentMap[w.ID] = append([]string{}, parentMap[v.ID]...)
				parentMap[w.ID] = append(parentMap[w.ID], v.ID)
			}
			nt.tree[v.ID] = append(nt.tree[v.ID], id)
			queue = append(queue, w)
		}
	}

	for _, val := range nt.tree {
		slices.Sort(val)
	}
	return nil
}

func (nt *NetworkTopology) toBlockInfos(domains topology.DomainMap) []*blockInfo {
	domainNames := slices.Sorted(maps.Keys(domains))

	blocks := make([]*blockInfo, 0, len(domainNames))
	for i, domainName := range domainNames {
		nodes := slices.DeleteFunc(slices.Sorted(maps.Keys(domains[domainName])), nt.skipNodeName)
		if len(nodes) == 0 {
			klog.Warningf("Skipping domain %q: Slurm cannot read any of its node names", domainName)
			continue
		}

		blocks = append(blocks, &blockInfo{
			id:    fmt.Sprintf("block%03d", i+1),
			name:  domainName,
			nodes: nodes,
		})
	}

	return blocks
}

func (nt *NetworkTopology) initBlocks(graph *topology.Graph) {
	if graph == nil {
		klog.Warning("block topology data not found")
		return
	}
	domains := graph.Domains
	if domains == nil {
		klog.Warning("block topology data not found")
		return
	}

	if len(domains) == 0 {
		klog.Warning("no blocks found in block topology")
		return
	}

	nt.domains = domains
	domainBlocks := nt.toBlockInfos(domains)
	nt.blocks = make([]*blockInfo, 0, len(domainBlocks))
	indx := 0

	if graph.Tiers == nil { // no tree data
		for _, bInfo := range domainBlocks {
			bInfo.indx = indx
			for _, node := range bInfo.nodes {
				hostInfo := domains[bInfo.name][node]
				if hostInfo == nil {
					klog.Warningf("initBlocks: missing host info for node %q in domain %q", node, bInfo.name)
					continue
				}
				nt.nodeInfo[node] = &nodeInfo{
					instanceID: hostInfo.InstanceID,
					blockID:    bInfo.id,
					blockIndx:  new(indx),
				}
				klog.V(4).InfoS("initBlocks: adding nodeInfo", "name", node, "blockID", bInfo.id, "blockIndx", indx)
			}
			nt.blocks = append(nt.blocks, bInfo)
			indx++
		}
	} else {
		// set block ID for each node
		blockMap := make(map[string]*blockInfo)
		for _, block := range domainBlocks {
			blockMap[block.id] = block
			for _, node := range block.nodes {
				if info, ok := nt.nodeInfo[node]; ok {
					info.blockID = block.id
				}
			}
		}
		// sort blocks according to the node appearance in the tree
		queue := []*topology.Vertex{graph.Tiers}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]

			if len(v.Vertices) == 0 { // a leaf (node)
				// check if this node hasn't been visited
				if nInfo, ok := nt.nodeInfo[v.Name]; ok && len(nInfo.blockID) != 0 && nInfo.blockIndx == nil {
					// mark all nodes in this block
					if block, ok := blockMap[nInfo.blockID]; ok {
						bInfo := nt.markBlockNodes(block, indx)
						nt.blocks = append(nt.blocks, bInfo)
						indx++
					}
				}
			} else {
				keys := slices.Sorted(maps.Keys(v.Vertices))
				for _, key := range keys {
					w := v.Vertices[key]
					queue = append(queue, w)
				}
			}
		}
	}
}

// markBlockNodes assigns provided block index to the block nodes
func (nt *NetworkTopology) markBlockNodes(block *blockInfo, indx int) *blockInfo {
	pIndx := new(indx)
	bInfo := &blockInfo{
		id:    block.id,
		name:  block.name,
		indx:  indx,
		nodes: slices.Clone(block.nodes),
	}
	for _, node := range bInfo.nodes {
		if info, ok := nt.nodeInfo[node]; ok {
			info.blockIndx = pIndx
		}
	}
	return bInfo
}

func (nt *NetworkTopology) Generate(wr io.Writer) *httperr.Error {
	_, err := nt.GenerateTopologyConfig(wr, false, false)
	return err
}

// GenerateTopologyConfig writes the topology file. dynamicNodes is true when the caller also writes per-node topology specs.
func (nt *NetworkTopology) GenerateTopologyConfig(wr io.Writer, skeletonOnly, dynamicNodes bool) ([]*TopologyUnit, *httperr.Error) {
	if dynamicNodes {
		if err := nt.checkSpecBlockNameFormats(); err != nil {
			return nil, httperr.NewError(http.StatusBadRequest, err.Error())
		}
	}
	if nt.writesTree() {
		nt.dropUnreadableSwitches(skeletonOnly, dynamicNodes)
	}
	topologies, httpErr := nt.GetTopologies(dynamicNodes)
	if httpErr != nil {
		return topologies, httpErr
	}

	if len(nt.config.Topologies) != 0 {
		return topologies, nt.toYamlTopology(wr, topologies, skeletonOnly)
	} else {
		if nt.config.Plugin == topology.TopologyBlock {
			return topologies, nt.toBlockTopology(wr, skeletonOnly, dynamicNodes)
		}
		if nt.everyTreeNodeSkipped() {
			return topologies, httperr.NewError(http.StatusBadRequest,
				"topology/tree: every node was skipped because Slurm cannot read its name or a switch name above it; check the warnings in the log")
		}
		return topologies, nt.toTreeTopology(wr, skeletonOnly)
	}
}

// writesTree reports whether the output includes a tree topology.
func (nt *NetworkTopology) writesTree() bool {
	if len(nt.config.Topologies) == 0 {
		return nt.config.Plugin != topology.TopologyBlock
	}
	for _, spec := range nt.config.Topologies {
		if spec.Plugin == topology.TopologyTree {
			return true
		}
	}
	return false
}

// everyTreeNodeSkipped reports whether the provider sent tree nodes but none of them can be written.
func (nt *NetworkTopology) everyTreeNodeSkipped() bool {
	sawNode := false
	for id, v := range nt.vertices {
		if id == "" || len(v.Vertices) != 0 {
			continue
		}
		if _, ok := nt.nodeInfo[v.Name]; ok && !nt.droppedNodes[v.Name] {
			return false
		}
		sawNode = true
	}
	return sawNode
}

func (nt *NetworkTopology) GetNodeTopologySpec(node string, topologies []*TopologyUnit) (string, *httperr.Error) {

	if _, exists := nt.nodeInfo[node]; !exists {
		return "", nil
	}

	if len(nt.config.Topologies) != 0 {
		return getTopologySpec(node, topologies)
	} else {
		nodeInfo, ok := nt.nodeInfo[node]
		if !ok {
			return "", nil
		}
		switch nt.config.Plugin {
		case topology.TopologyBlock:
			if nodeInfo.blockID == "" {
				// Node's block was dropped; avoid emitting malformed "default:".
				return "", nil
			}
			return fmt.Sprintf("default:%s", nodeInfo.blockID), nil
		case topology.TopologyTree:
			if nt.droppedNodes[node] {
				return "", nil
			}
			return fmt.Sprintf("default:%s", strings.Join(nodeInfo.switches, ":")), nil
		default:
			return "", nil
		}
	}
}
