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

package topology

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func createVertex(name string, children ...*Vertex) *Vertex {
	v := &Vertex{
		Name: name,
		ID:   name,
	}

	if len(children) != 0 {
		v.Vertices = make(map[string]*Vertex)
		for _, w := range children {
			v.Vertices[w.ID] = w
		}
	}
	return v
}

func getTestGraph() ([]*Vertex, *Vertex) {
	a := createVertex("A")
	b := createVertex("B")
	c := createVertex("C")
	d := createVertex("D")

	l1 := createVertex("L1", a, b)
	l2 := createVertex("L2", a, b)
	l3 := createVertex("L3", a, b)
	l4 := createVertex("L4", a, b)
	l5 := createVertex("L5", c, d)
	l6 := createVertex("L6", c, d)
	l7 := createVertex("L7", c, d)
	l8 := createVertex("L8", c, d)

	s1 := createVertex("S1", l1, l5)
	s2 := createVertex("S2", l1, l5)
	s3 := createVertex("S3", l2, l6)
	s4 := createVertex("S4", l2, l6)
	s5 := createVertex("S5", l3, l7)
	s6 := createVertex("S6", l3, l7)
	s7 := createVertex("S7", l4, l8)
	s8 := createVertex("S8", l4, l8)

	c1 := createVertex("C1", s1, s3, s5, s7)
	c2 := createVertex("C2", s1, s3, s5, s7)
	c3 := createVertex("C3", s2, s4, s6, s8)
	c4 := createVertex("C4", s2, s4, s6, s8)

	expected := createVertex("C1",
		createVertex("S1",
			createVertex("L1", createVertex("A"), createVertex("B")),
			createVertex("L5", createVertex("C"), createVertex("D"))))
	return []*Vertex{c1, c2, c3, c4}, expected
}

func TestMerger(t *testing.T) {
	graph, expected := getTestGraph()
	requireMergedTree(t, NewMerger(graph), expected)
}

func TestMergerEmpty(t *testing.T) {
	requireMergedTree(t, NewMerger(nil), nil)
}

func getFatTreeGraph() ([]*Vertex, *Vertex) {
	// A k=4 fat-tree has four pods, each with two edge switches, two
	// aggregation switches, and four hosts. Each edge connects to both
	// aggregation switches in its pod. Core group j contains two switches,
	// each connected to aggregation switch j in every pod.
	//
	// Four core switches, in two groups:
	//
	//     core-1-1       core-1-2         core-2-1       core-2-2
	//         |             |               |             |
	//         +------+------+               +------+------+
	//                |                             |
	//       +-----+--+--+-----+            +-----+--+--+-----+
	//       |     |     |     |            |     |     |     |
	//     a-1-1 a-2-1 a-3-1 a-4-1        a-1-2 a-2-2 a-3-2 a-4-2
	//
	// Each bus denotes a complete bipartite connection: both cores in a
	// group connect to all four aggregations below them. Buses and junctions
	// are drawing shorthand, not extra switches or core-to-core links.
	//
	//        Pod 1           Pod 2           Pod 3           Pod 4
	//     a-1-1 a-1-2     a-2-1 a-2-2     a-3-1 a-3-2     a-4-1 a-4-2
	//       | \ / |         | \ / |         | \ / |         | \ / |
	//       |  X  |         |  X  |         |  X  |         |  X  |
	//       | / \ |         | / \ |         | / \ |         | / \ |
	//     e-1-1 e-1-2     e-2-1 e-2-2     e-3-1 e-3-2     e-4-1 e-4-2
	//       /\    /\        /\    /\        /\    /\        /\    /\
	//      1  2  1  2      1  2  1  2      1  2  1  2      1  2  1  2
	//
	// a-p-j = aggregation-p-j; e-p-i = edge-p-i. Beneath each edge-p-i,
	// the leaves numbered 1 and 2 are host-p-i-1 and host-p-i-2.
	var aggregations [4][2]*Vertex
	for pod := 1; pod <= 4; pod++ {
		edges := make([]*Vertex, 0, 2)
		for edge := 1; edge <= 2; edge++ {
			hosts := make([]*Vertex, 0, 2)
			for host := 1; host <= 2; host++ {
				hosts = append(hosts, createVertex(fmt.Sprintf("host-%d-%d-%d", pod, edge, host)))
			}
			edges = append(edges, createVertex(fmt.Sprintf("edge-%d-%d", pod, edge), hosts...))
		}
		for aggregation := 1; aggregation <= 2; aggregation++ {
			aggregations[pod-1][aggregation-1] = createVertex(
				fmt.Sprintf("aggregation-%d-%d", pod, aggregation), edges...)
		}
	}

	cores := make([]*Vertex, 0, 4)
	for group := 1; group <= 2; group++ {
		children := make([]*Vertex, 0, 4)
		for pod := range aggregations {
			children = append(children, aggregations[pod][group-1])
		}
		for core := 1; core <= 2; core++ {
			cores = append(cores, createVertex(fmt.Sprintf("core-%d-%d", group, core), children...))
		}
	}

	// Once each pod's aggregation pair merges, all four cores have the
	// same children and collapse to one root: 1 core -> 4 pods -> 8 edges
	// -> 16 hosts. This preserves locality, not physical path redundancy.
	expectedPods := make([]*Vertex, 0, 4)
	for pod := 1; pod <= 4; pod++ {
		edges := make([]*Vertex, 0, 2)
		for edge := 1; edge <= 2; edge++ {
			edges = append(edges, createVertex(fmt.Sprintf("edge-%d-%d", pod, edge),
				createVertex(fmt.Sprintf("host-%d-%d-1", pod, edge)),
				createVertex(fmt.Sprintf("host-%d-%d-2", pod, edge))))
		}
		expectedPods = append(expectedPods, createVertex(fmt.Sprintf("aggregation-%d-1", pod), edges...))
	}
	return cores, createVertex("core-1-1", expectedPods...)
}

func TestMergerFourAryFatTree(t *testing.T) {
	graph, expected := getFatTreeGraph()
	merger := NewMerger(graph)
	// Check the full physical fabric before reducing any redundant switches.
	require.Len(t, merger.tiers, 4)
	for tier, count := range []int{16, 8, 8, 4} {
		require.Len(t, merger.tiers[tier], count)
	}
	requireMergedTree(t, merger, expected)
}

func requireMergedTree(t *testing.T, merger *Merger, expected *Vertex) {
	t.Helper()
	merger.Merge()
	if expected == nil {
		require.Nil(t, merger.TopTier())
		return
	}
	require.Equal(t, []*Vertex{expected}, merger.TopTier())

	// A tree must reach every vertex exactly once; matching tier counts
	// alone would also allow a DAG with shared children.
	seen := make(map[string]bool)
	var visit func(*Vertex)
	visit = func(vertex *Vertex) {
		require.False(t, seen[vertex.ID], "vertex %s has multiple paths from the root", vertex.ID)
		seen[vertex.ID] = true
		for _, child := range vertex.Vertices {
			visit(child)
		}
	}
	for _, root := range merger.TopTier() {
		visit(root)
	}
}
