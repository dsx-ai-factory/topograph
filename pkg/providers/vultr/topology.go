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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

func validID(id string) bool { return strings.TrimSpace(id) != "" }

// groupID is stable across accounts, input ordering, pages, and requested node
// subsets. JSON encoding avoids ambiguous delimiters; including the tier keeps
// physical switch sets at different levels distinct. 192 bits fit label limits.
func groupID(level int, switches []string) string {
	data, _ := json.Marshal(struct {
		Tier     int
		Switches []string
	}{level, switches})
	digest := sha256.Sum256(data)
	return fmt.Sprintf("vultr-%x", digest[:24])
}

func normalize(inventory []node) ([]*topology.InstanceTopology, *httperr.Error) {
	normalized := make([]*topology.InstanceTopology, 0, len(inventory))
	seen := make(map[string]bool)
	// At a given tier, every physical switch must belong to exactly one set.
	type switchKey struct {
		level int
		id    string
	}
	membership := make(map[switchKey]string)
	parents := make(map[string]string)
	for _, n := range inventory {
		if !validID(n.ID) || seen[n.ID] {
			return nil, httperr.NewError(http.StatusBadGateway, "Vultr node IDs must be nonempty and unique")
		}
		seen[n.ID] = true
		inst := &topology.InstanceTopology{InstanceID: n.ID}
		var path []string
		if n.Fabric != nil {
			if len(n.Fabric.Tiers) == 0 {
				return nil, httperr.NewError(http.StatusBadGateway, "Vultr fabric must contain at least one tier")
			}
			for i, t := range n.Fabric.Tiers {
				if t.Tier != i+1 || len(t.SwitchIDs) == 0 {
					return nil, httperr.NewError(http.StatusBadGateway, "Vultr tiers must be contiguous and ordered from 1 with nonempty switch sets")
				}
				switches := slices.Clone(t.SwitchIDs)
				slices.Sort(switches)
				for j, sw := range switches {
					if !validID(sw) || (j > 0 && switches[j-1] == sw) {
						return nil, httperr.NewError(http.StatusBadGateway, "Vultr switch IDs must be nonempty and unique within each tier")
					}
				}
				id := groupID(t.Tier, switches)
				for _, sw := range switches {
					key := switchKey{t.Tier, sw}
					if previous, ok := membership[key]; ok && previous != id {
						return nil, httperr.NewError(http.StatusBadGateway, fmt.Sprintf("Vultr switch sets partially overlap at tier %d", t.Tier))
					}
					membership[key] = id
				}
				path = append(path, id)
			}
		}
		for i, id := range path {
			parent := ""
			if i+1 < len(path) {
				parent = path[i+1]
			}
			if previous, ok := parents[id]; ok && previous != parent {
				return nil, httperr.NewError(http.StatusBadGateway, "Vultr switch group has conflicting parent paths")
			}
			parents[id] = parent
		}
		inst.FabricTiers = topology.ClosestFirstFabricTiers(path...)
		if n.ScaleUp == nil || n.ScaleUp.Supported == nil {
			return nil, httperr.NewError(http.StatusBadGateway, "Vultr scale_up_domain.supported is required")
		}
		d := n.ScaleUp
		if *d.Supported {
			if d.Type == nil || *d.Type != "nvlink" || d.DomainID == nil || !validID(*d.DomainID) {
				return nil, httperr.NewError(http.StatusBadGateway, "supported Vultr scale-up domains require type nvlink and a nonempty domain_id")
			}
			inst.XclrDomainID = *d.DomainID
		}
		// Attach metadata so the graph engine exports the same logical paths.
		inst.Instance = &topology.Instance{ID: n.ID}
		normalized = append(normalized, inst)
	}
	return normalized, nil
}
