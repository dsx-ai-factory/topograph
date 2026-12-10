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
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const maxTopologyDepth = 256

// fabric is the multi-parent view of one region's switches. Every uplink and
// every host attachment is kept; hostPaths reduces them to one path per host.
type fabric struct {
	parents map[string][]string // switch name -> sorted unique uplink names
	leaves  map[string][]string // host UUID -> sorted unique attached switch names
}

func (p *Provider) regionSwitches(ctx context.Context, region string, size int) ([]Switch, *httperr.Error) {
	var switches []Switch
	var pages int
	for page := 1; ; page++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, httperr.NewError(http.StatusBadGateway, ctxErr.Error())
		}
		response, err := p.client.Topology(ctx, region, size, page)
		if err != nil {
			return nil, err
		}
		if response == nil || response.Region != region || response.Data == nil || response.Page != page || response.Pages < 0 {
			return nil, httperr.NewError(http.StatusBadGateway, "invalid Akamai topology response or pagination metadata")
		}
		if page == 1 {
			pages = response.Pages
		} else if response.Pages != pages {
			return nil, httperr.NewError(http.StatusBadGateway, "inconsistent Akamai topology page count")
		}
		switches = append(switches, response.Data...)
		if page >= pages {
			return switches, nil
		}
	}
}

// indexSwitches combines uplinks and host attachments across repeated records.
func indexSwitches(ctx context.Context, records []Switch) (*fabric, error) {
	parents := map[string]map[string]bool{}
	leaves := map[string]map[string]bool{}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.TrimSpace(record.Name) == "" {
			return nil, fmt.Errorf("akamai switch has no name")
		}
		if parents[record.Name] == nil {
			parents[record.Name] = map[string]bool{}
		}
		for _, uplink := range record.Uplinks {
			if strings.TrimSpace(uplink.Device) == "" {
				return nil, fmt.Errorf("akamai switch %q has an empty uplink device", record.Name)
			}
			parents[record.Name][uplink.Device] = true
		}
		for _, host := range record.Hosts {
			if strings.TrimSpace(host.UUID) == "" {
				return nil, fmt.Errorf("akamai switch %q has an empty host UUID", record.Name)
			}
			if leaves[host.UUID] == nil {
				leaves[host.UUID] = map[string]bool{}
			}
			leaves[host.UUID][record.Name] = true
		}
	}
	f := &fabric{parents: make(map[string][]string, len(parents)), leaves: make(map[string][]string, len(leaves))}
	for name, set := range parents {
		f.parents[name] = slices.Sorted(maps.Keys(set))
	}
	for id, set := range leaves {
		f.leaves[id] = slices.Sorted(maps.Keys(set))
	}
	return f, nil
}

// dag is the switch graph reachable upward from the requested hosts. Vertices
// are shared, so a switch with several uplinks has several parents.
type dag struct {
	region   string
	fabric   *fabric
	vertices map[string]*topology.Vertex // API switch name -> vertex
	names    map[string]string           // vertex ID -> API switch name
	height   map[string]int              // API switch name -> distance from hosts
	active   map[string]bool
	roots    []string
	layered  bool
}

// attach links child under the named switch, then walks the switch's uplinks.
// Each switch is expanded once; the active set detects cycles without
// rejecting a shared ancestor.
func (d *dag) attach(name string, child *topology.Vertex, height int) error {
	if height > maxTopologyDepth {
		return fmt.Errorf("akamai topology exceeds depth limit")
	}
	if d.active[name] {
		return fmt.Errorf("cycle in Akamai uplinks at switch %q", name)
	}
	uplinks, known := d.fabric.parents[name]
	if !known {
		return fmt.Errorf("akamai uplink references unknown switch %q", name)
	}
	if v, seen := d.vertices[name]; seen {
		v.Vertices[child.ID] = child
		if d.height[name] != height {
			d.layered = false
		}
		return nil
	}
	id := switchID(d.region, name)
	v := &topology.Vertex{ID: id, Name: id, Vertices: map[string]*topology.Vertex{child.ID: child}}
	d.vertices[name] = v
	d.names[id] = name
	d.height[name] = height
	if len(uplinks) == 0 {
		d.roots = append(d.roots, name)
		return nil
	}
	d.active[name] = true
	defer delete(d.active, name)
	for _, parent := range uplinks {
		if err := d.attach(parent, v, height+1); err != nil {
			return err
		}
	}
	return nil
}

// hostPaths returns one leaf-to-root path of API switch names per attached
// host. Hosts with no attachment are omitted.
//
// All uplinks and attachments are first assembled into a DAG. topology.Merger
// then collapses switches that serve identical children, which turns a
// redundant fabric (dual-homed hosts, leaves with several spine uplinks) into
// a tree. Merger builds its tiers breadth-first, so it runs separately on each
// group of roots at equal height, and only when every switch sits at a single
// height. Any multi-parent vertex left after merging resolves to the first
// parent reached when walking switches in API-name order.
func (f *fabric) hostPaths(ctx context.Context, region string, hosts []string) (map[string][]string, error) {
	d := &dag{
		region: region, fabric: f, layered: true,
		vertices: map[string]*topology.Vertex{}, names: map[string]string{},
		height: map[string]int{}, active: map[string]bool{},
	}
	hostSet := map[string]bool{}
	for _, id := range hosts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		leaves := f.leaves[id]
		if len(leaves) == 0 {
			continue
		}
		hostSet[id] = true
		host := &topology.Vertex{ID: id}
		for _, leaf := range leaves {
			if err := d.attach(leaf, host, 1); err != nil {
				return nil, err
			}
		}
	}

	var tops []*topology.Vertex
	if d.layered {
		groups := map[int][]*topology.Vertex{}
		for _, name := range d.roots {
			groups[d.height[name]] = append(groups[d.height[name]], d.vertices[name])
		}
		for _, height := range slices.Sorted(maps.Keys(groups)) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			merger := topology.NewMerger(groups[height])
			merger.Merge()
			tops = append(tops, merger.TopTier()...)
		}
	} else {
		klog.Warningf("Akamai region %q has switches at inconsistent heights; skipping switch merge", region)
		for _, name := range d.roots {
			tops = append(tops, d.vertices[name])
		}
	}

	// Hosts have no switch name, so direct attachments sort before child switches.
	bySwitchName := func(a, b *topology.Vertex) int {
		return strings.Compare(d.names[a.ID], d.names[b.ID])
	}
	slices.SortFunc(tops, bySwitchName)
	paths := map[string][]string{}
	visited := map[string]bool{}
	var walk func(v *topology.Vertex, rootFirst []string)
	walk = func(v *topology.Vertex, rootFirst []string) {
		if visited[v.ID] {
			return
		}
		visited[v.ID] = true
		rootFirst = append(rootFirst, d.names[v.ID])
		children := slices.Collect(maps.Values(v.Vertices))
		slices.SortFunc(children, bySwitchName)
		for _, child := range children {
			if !hostSet[child.ID] {
				walk(child, rootFirst)
				continue
			}
			if _, done := paths[child.ID]; !done {
				path := slices.Clone(rootFirst)
				slices.Reverse(path)
				paths[child.ID] = path
			}
		}
	}
	for _, top := range tops {
		walk(top, nil)
	}
	return paths, nil
}

func switchID(region, name string) string {
	// Hash an unambiguous pair into a Kubernetes-label-safe, region-scoped ID.
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%s%s", len(region), region, name))
	return "sw-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))
}

func groupRequests(instances []topology.ComputeInstances) (map[string]map[string]string, error) {
	regions := map[string]map[string]string{}
	owners := map[string]string{}
	for _, ci := range instances {
		if len(ci.Instances) == 0 {
			continue
		}
		if strings.TrimSpace(ci.Region) == "" {
			return nil, fmt.Errorf("must specify region")
		}
		if regions[ci.Region] == nil {
			regions[ci.Region] = map[string]string{}
		}
		for id, name := range ci.Instances {
			if strings.TrimSpace(id) == "" {
				return nil, fmt.Errorf("akamai host UUID must not be empty")
			}
			if owner, exists := owners[id]; exists && (owner != ci.Region || regions[ci.Region][id] != name) {
				return nil, fmt.Errorf("akamai host UUID has conflicting region or node mappings")
			}
			owners[id] = ci.Region
			regions[ci.Region][id] = name
		}
	}
	return regions, nil
}

func (p *Provider) generateGraph(ctx context.Context, pageSize *int, instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {
	size := maxPageSize
	if pageSize != nil {
		if *pageSize < minPageSize || *pageSize > maxPageSize {
			return nil, httperr.NewError(http.StatusBadRequest, fmt.Sprintf("pageSize must be between %d and %d", minPageSize, maxPageSize))
		}
		size = *pageSize
	}
	regions, requestErr := groupRequests(instances)
	if requestErr != nil {
		return nil, httperr.NewError(http.StatusBadRequest, requestErr.Error())
	}

	cluster := topology.NewClusterTopology()
	layers := map[string][]string{} // host UUID -> untrimmed API switch names
	missing := map[string]bool{}
	for _, region := range slices.Sorted(maps.Keys(regions)) {
		records, err := p.regionSwitches(ctx, region, size)
		if err != nil {
			return nil, err
		}
		f, indexErr := indexSwitches(ctx, records)
		if indexErr != nil {
			return nil, httperr.NewError(http.StatusBadGateway, indexErr.Error())
		}
		hostIDs := slices.Sorted(maps.Keys(regions[region]))
		paths, pathErr := f.hostPaths(ctx, region, hostIDs)
		if pathErr != nil {
			return nil, httperr.NewError(http.StatusBadGateway, pathErr.Error())
		}
		for _, id := range hostIDs {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, httperr.NewError(http.StatusBadGateway, ctxErr.Error())
			}
			path, ok := paths[id]
			if !ok {
				missing[id] = true
				continue
			}
			tiers := topology.ClosestFirstFabricTiers(path...)
			for i, name := range path {
				tiers[i].ID = switchID(region, name)
				tiers[i].Name = tiers[i].ID
			}
			instance, ok := p.metadata[id]
			if !ok {
				instance = topology.Instance{ID: id}
			}
			cluster.Append(&topology.InstanceTopology{InstanceID: id, FabricTiers: tiers, Instance: &instance})
			layers[id] = path
		}
	}

	graph := cluster.ToGraph(p.name, instances, p.params.TrimTiers, false)
	if graph.Instances == nil && len(layers)+len(missing) > 0 {
		graph.Instances = map[string]topology.Instance{}
	}
	for id, path := range layers {
		instance := graph.Instances[id]
		// Scheduler names are scoped; instance output retains the API switch names.
		instance.NetworkLayers = slices.Clone(path[:max(0, len(path)-p.params.TrimTiers)])
		graph.Instances[id] = instance
	}
	for id := range missing {
		instance := p.metadata[id]
		instance.ID = id
		instance.NetworkLayers = []string{}
		graph.Instances[id] = instance
	}
	return graph, nil
}
