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
	"net/http"
	"strings"

	"github.com/dsx-ai-factory/topograph/internal/cluset"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// toTreeTopology generates SLURM cluster topology config in "topology/tree" format
// When skeletonOnly is true, only the top-level (root) switches are emitted,
// each declared by name alone with neither its Switches= nor Nodes= list.
func (nt *NetworkTopology) toTreeTopology(wr io.Writer, skeletonOnly bool) *httperr.Error {
	visited := make(map[string]bool)
	queue := []string{""}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if visited[id] {
			continue
		}
		visited[id] = true
		if nt.droppedSwitches[id] {
			// Slurm cannot read this switch, so it and everything below it are left out.
			continue
		}
		v, ok := nt.vertices[id]
		if !ok {
			return httperr.NewError(http.StatusBadGateway, fmt.Sprintf("missing vertex with ID %q", id))
		}
		if err := nt.writeVertex(wr, v, skeletonOnly); err != nil {
			return httperr.NewError(http.StatusInternalServerError, err.Error())
		}
		if skeletonOnly && id != "" {
			// id is a top-level switch; stop descending so intermediate and
			// leaf switches below it are never visited or written.
			continue
		}
		queue = append(queue, nt.tree[id]...)
	}
	return nil
}

func (nt *NetworkTopology) writeVertex(wr io.Writer, v *topology.Vertex, skeletonOnly bool) error {
	if len(v.ID) == 0 {
		return nil
	}

	var comment, name string
	if len(v.Name) == 0 {
		name = v.ID
	} else {
		comment = fmt.Sprintf("# %s=%s\n", v.Name, v.ID)
		name = v.Name
	}

	if skeletonOnly {
		if len(v.Vertices) == 0 {
			// v is a compute node, not a switch (e.g. trimTiers removed every
			// fabric tier, so the instance itself sits directly under the
			// root); there is no switch to declare.
			return nil
		}
		// Declare the switch by name alone: a Switches= list would change
		// whenever an intermediate switch below it is added or removed,
		// which would defeat skeleton-only's purpose of avoiding a reconfigure.
		_, err := fmt.Fprintf(wr, "%sSwitchName=%s\n", comment, name)
		return err
	}

	switches := make([]string, 0, len(v.Vertices))
	nodes := make([]string, 0, len(v.Vertices))
	for _, w := range v.Vertices {
		if len(w.Vertices) == 0 {
			// initTree records only the nodes Slurm can read.
			if _, ok := nt.nodeInfo[w.Name]; ok {
				nodes = append(nodes, w.Name)
			}
		} else if !nt.droppedSwitches[w.ID] {
			if len(w.Name) != 0 {
				switches = append(switches, w.Name)
			} else {
				switches = append(switches, w.ID)
			}
		}
	}

	if len(switches) != 0 {
		_, err := fmt.Fprintf(wr, "%sSwitchName=%s Switches=%s\n", comment, name, strings.Join(cluset.Compact(switches), ","))
		if err != nil {
			return err
		}
	}

	if len(nodes) != 0 {
		_, err := fmt.Fprintf(wr, "%sSwitchName=%s Nodes=%s\n", comment, name, strings.Join(cluset.Compact(nodes), ","))
		if err != nil {
			return err
		}
	}
	if len(v.Vertices) != 0 && len(switches) == 0 && len(nodes) == 0 {
		// Every node and switch under this switch was skipped.
		// Its parent's Switches= list still names it, and Slurm rejects an undeclared child switch.
		_, err := fmt.Fprintf(wr, "%sSwitchName=%s\n", comment, name)
		return err
	}
	return nil
}
