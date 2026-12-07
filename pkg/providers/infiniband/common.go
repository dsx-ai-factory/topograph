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

package infiniband

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/pkg/ib"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type IBNetDiscover interface {
	Run(context.Context, string) (*bytes.Buffer, error)
}

func getIbTree(ctx context.Context, cis []topology.ComputeInstances, ibnetdiscover IBNetDiscover) (*topology.Vertex, error) {
	nodeVisited := make(map[string]bool)
	rootMap := make(map[string]*topology.Vertex)
	// nodes that an ibnetdiscover run from the node itself did not report
	var unmatched []string

	for _, node := range topology.GetNodeNameList(cis) {
		if _, exists := nodeVisited[node]; !exists {
			stdout, err := ibnetdiscover.Run(ctx, node)
			if err != nil {
				klog.Warningf("failed to run ibnetdiscover: %v", err)
				continue
			}
			if strings.Contains(stdout.String(), "Topology file:") {
				ibRoots, hca, err := ib.GenerateTopologyConfig(stdout.Bytes(), cis)
				if err != nil {
					return nil, fmt.Errorf("IB GenerateTopologyConfig failed: %v", err)
				}
				// mark the visited nodes
				for _, nodeName := range hca {
					nodeVisited[nodeName] = true
				}
				for _, v := range ibRoots {
					rootMap[v.ID] = v
				}
				if !nodeVisited[node] {
					unmatched = append(unmatched, node)
				}
			} else {
				klog.Warningf("Missing ibnetdiscover output for node %q", node)
			}
		}
	}
	warnUnmatchedNodes(unmatched, nodeVisited)

	roots := make([]*topology.Vertex, 0, len(rootMap))
	for _, v := range rootMap {
		roots = append(roots, v)
	}

	merger := topology.NewMerger(roots)
	treeRoot := &topology.Vertex{
		Vertices: make(map[string]*topology.Vertex),
	}
	for _, v := range merger.TopTier() {
		treeRoot.Vertices[v.ID] = v
	}

	return treeRoot, nil
}

// warnUnmatchedNodes logs, in one line, the nodes that ibnetdiscover ran from
// but that no HCA host name resolved to, so no run left them in the topology.
// A node without any trace in the output is dropped silently. The usual cause
// is that its HCAs still have the node description that the firmware sets, which
// carries no host name. Another is a host name that resolveNodeNames rejects as
// ambiguous or conflicting, which has its own earlier warning.
func warnUnmatchedNodes(nodes []string, visited map[string]bool) {
	unmatched := slices.DeleteFunc(nodes, func(node string) bool { return visited[node] })
	if len(unmatched) == 0 {
		return
	}
	slices.Sort(unmatched)
	unmatched = slices.Compact(unmatched)
	klog.Warningf("%d node(s) left out of the topology because no HCA host name resolved to the node: %q. "+
		"An HCA node description must read \"<host name> <device>\", for example \"node-01 mlx5_0\"; "+
		"one that still has the firmware default, such as \"MT4129 ConnectX7   Mellanox Technologies\", has no host name. "+
		"Run rdma-ndd or write the description to /sys/class/infiniband/<device>/node_desc. "+
		"If the descriptions already carry host names, look for earlier warnings about ambiguous or conflicting host names. "+
		"See docs/providers/infiniband.md", len(unmatched), unmatched)
}
