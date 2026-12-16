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
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type testIBNetDiscover struct {
	err  bool
	runs int
}

// staticIBNetDiscover returns the same ibnetdiscover output for every node.
type staticIBNetDiscover struct {
	output string
}

func (s *staticIBNetDiscover) Run(context.Context, string) (*bytes.Buffer, error) {
	return bytes.NewBufferString(s.output), nil
}

// captureKlog sends klog warnings and errors to a buffer for the rest of the
// test. klog writes a warning to the info output as well, so the other
// severities are discarded to keep every line in the buffer once.
func captureKlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	klog.LogToStderr(false)
	klog.SetOutput(io.Discard)
	klog.SetOutputBySeverity("WARNING", &buf)
	t.Cleanup(func() {
		klog.SetOutput(os.Stderr)
		klog.LogToStderr(true)
	})
	return &buf
}

func (h *testIBNetDiscover) Run(ctx context.Context, node string) (*bytes.Buffer, error) {
	h.runs++
	if h.err {
		return nil, errors.New("error")
	}
	data, err := os.ReadFile("../../../tests/output/ibnetdiscover/example.out")
	if err != nil {
		return nil, err
	}
	return bytes.NewBuffer(data), nil
}

func TestGetIbTree(t *testing.T) {
	testCases := []struct {
		name string
		err  bool
		root *topology.Vertex
	}{
		{
			name: "Case 1: error in ibnetdiscover",
			err:  true,
			root: &topology.Vertex{Vertices: map[string]*topology.Vertex{}},
		},
		{
			name: "Case 2: valid input",
			root: &topology.Vertex{
				Vertices: map[string]*topology.Vertex{
					"S-2c5eab0300b879c0": {
						ID: "S-2c5eab0300b879c0",
						Vertices: map[string]*topology.Vertex{
							"S-2c5eab0300c25f00": {
								ID: "S-2c5eab0300c25f00",
								Vertices: map[string]*topology.Vertex{
									"S-2c5eab0300c26140": {
										ID: "S-2c5eab0300c26140",
										Vertices: map[string]*topology.Vertex{
											"b07-p1-dgx-07-c01": {
												Name: "b07-p1-dgx-07-c01",
												ID:   "b07-p1-dgx-07-c01",
											},
											"b07-p1-dgx-07-c02": {
												Name: "b07-p1-dgx-07-c02",
												ID:   "b07-p1-dgx-07-c02",
											},
											"b07-p1-dgx-07-c03": {
												Name: "b07-p1-dgx-07-c03",
												ID:   "b07-p1-dgx-07-c03",
											},
											"b07-p1-dgx-07-c04": {
												Name: "b07-p1-dgx-07-c04",
												ID:   "b07-p1-dgx-07-c04",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	ctx := context.TODO()
	cis := []topology.ComputeInstances{
		{
			Region: "on-prem",
			Instances: map[string]string{
				"b07-p1-dgx-07-c01": "b07-p1-dgx-07-c01",
				"b07-p1-dgx-07-c02": "b07-p1-dgx-07-c02",
				"b07-p1-dgx-07-c03": "b07-p1-dgx-07-c03",
				"b07-p1-dgx-07-c04": "b07-p1-dgx-07-c04",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			root, err := getIbTree(ctx, cis, &testIBNetDiscover{err: tc.err})
			require.NoError(t, err)
			require.NotNil(t, root)
			require.Equal(t, tc.root, root)
		})
	}
}

func TestGetIbTreeFQDNNodes(t *testing.T) {
	instances := map[string]string{}
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("b07-p1-dgx-07-c%02d.example.com", i)
		instances[name] = name
	}
	cis := []topology.ComputeInstances{{Region: "on-prem", Instances: instances}}

	ibnetdiscover := &testIBNetDiscover{}
	root, err := getIbTree(context.TODO(), cis, ibnetdiscover)
	require.NoError(t, err)

	// ibnetdiscover output reports short host names; once they resolve to
	// the FQDN node names, a single run covers every node on the fabric.
	require.Equal(t, 1, ibnetdiscover.runs)
	leaf := root.Vertices["S-2c5eab0300b879c0"].Vertices["S-2c5eab0300c25f00"].Vertices["S-2c5eab0300c26140"]
	require.NotNil(t, leaf)
	require.Len(t, leaf.Vertices, 4)
	require.Contains(t, leaf.Vertices, "b07-p1-dgx-07-c01.example.com")
}

// firmwareDesc is the node description that the adapter firmware sets. It
// names the adapter, not the host.
const firmwareDesc = "MT4129 ConnectX7   Mellanox Technologies"

// leafOutput returns the ibnetdiscover output of one leaf switch whose HCAs
// have the given node descriptions.
func leafOutput(descriptions ...string) string {
	var out strings.Builder
	out.WriteString("#\n# Topology file: generated on Wed Aug  6 16:11:23 2025\n#\n\n")
	out.WriteString("Switch\t5 \"S-leaf\"\t\t# \"MF0;leaf:MQM9700/U1\" enhanced port 0 lid 2 lmc 0\n")
	for i, desc := range descriptions {
		fmt.Fprintf(&out, "[%d]\t\"H-%d\"[1]\t\t# \"%s\" lid %d 4xNDR\n", i+1, i, desc, i+4)
	}
	for i, desc := range descriptions {
		fmt.Fprintf(&out, "\nCa\t1 \"H-%d\"\t\t# \"%s\"\n[1](%d)\t\"S-leaf\"[%d]\t\t# \"MF0;leaf:MQM9700/U1\" lid 2 4xNDR\n", i, desc, i, i+1)
	}
	return out.String()
}

// scriptedIBNetDiscover returns one output per run, in order.
type scriptedIBNetDiscover struct {
	outputs []string
	runs    int
}

func (s *scriptedIBNetDiscover) Run(context.Context, string) (*bytes.Buffer, error) {
	if s.runs >= len(s.outputs) {
		return nil, errors.New("unexpected ibnetdiscover run")
	}
	s.runs++
	return bytes.NewBufferString(s.outputs[s.runs-1]), nil
}

func requestOf(names ...string) []topology.ComputeInstances {
	instances := make(map[string]string, len(names))
	for _, name := range names {
		instances[name] = name
	}
	return []topology.ComputeInstances{{Region: "on-prem", Instances: instances}}
}

func TestGetIbTreeWarnsAboutNodesWithoutHostNameHCA(t *testing.T) {
	logs := captureKlog(t)
	output := leafOutput("node-a mlx5_0", firmwareDesc, "node-c mlx5_0", firmwareDesc)

	root, err := getIbTree(context.TODO(), requestOf("node-a", "node-b", "node-c", "node-d"), &staticIBNetDiscover{output: output})
	require.NoError(t, err)
	klog.Flush()

	// The nodes without a host name in any HCA node description are left out.
	leaf := root.Vertices["S-leaf"]
	require.NotNil(t, leaf)
	require.Len(t, leaf.Vertices, 2)
	require.Contains(t, leaf.Vertices, "node-a")
	require.Contains(t, leaf.Vertices, "node-c")

	// A single warning names them, and only them.
	require.Equal(t, 1, strings.Count(logs.String(), "left out of the topology"))
	require.Contains(t, logs.String(), `["node-b" "node-d"]`)
	require.NotContains(t, logs.String(), "node-a")
	require.NotContains(t, logs.String(), "node-c")
	require.Contains(t, logs.String(), "rdma-ndd")
}

// A node can be left out although its HCA descriptions start with its name:
// two HCAs report different FQDNs for the same short node name, so neither
// resolves to the node. The warning does not claim that a host name is
// missing, and the warning about the conflicting names comes first.
func TestGetIbTreeWarnsAboutNodesWithConflictingHostNames(t *testing.T) {
	logs := captureKlog(t)
	output := leafOutput("node-01.a mlx5_0", "node-01.b mlx5_1", "node-02 mlx5_0")

	root, err := getIbTree(context.TODO(), requestOf("node-01", "node-02"), &staticIBNetDiscover{output: output})
	require.NoError(t, err)
	klog.Flush()

	leaf := root.Vertices["S-leaf"]
	require.NotNil(t, leaf)
	require.Len(t, leaf.Vertices, 1)
	require.Contains(t, leaf.Vertices, "node-02")

	require.Contains(t, logs.String(), "which other HCAs report as")
	require.Equal(t, 1, strings.Count(logs.String(), "left out of the topology"))
	require.Contains(t, logs.String(), `["node-01"]`)
	require.Contains(t, logs.String(), "no HCA host name resolved to them")
}

// The instances of a request map an instance ID to a node name, so two IDs
// can carry the same name. The node is listed once, and counted once.
func TestGetIbTreeWarnsOnceForDuplicateNodeName(t *testing.T) {
	logs := captureKlog(t)
	output := leafOutput("node-a mlx5_0", firmwareDesc)
	cis := []topology.ComputeInstances{{
		Region:    "on-prem",
		Instances: map[string]string{"i-1": "node-a", "i-2": "node-b", "i-3": "node-b"},
	}}

	_, err := getIbTree(context.TODO(), cis, &staticIBNetDiscover{output: output})
	require.NoError(t, err)
	klog.Flush()

	require.Equal(t, 1, strings.Count(logs.String(), "left out of the topology"))
	require.Contains(t, logs.String(), `1 node(s) left out`)
	require.Contains(t, logs.String(), `["node-b"]`)
}

// A node that its own run did not find is not reported when a run from
// another node resolves it, whatever the order of the nodes.
func TestGetIbTreeNoWarningWhenLaterRunMatches(t *testing.T) {
	logs := captureKlog(t)
	ibnetdiscover := &scriptedIBNetDiscover{outputs: []string{
		leafOutput(firmwareDesc, firmwareDesc),
		leafOutput("node-a mlx5_0", "node-b mlx5_0"),
	}}

	root, err := getIbTree(context.TODO(), requestOf("node-a", "node-b"), ibnetdiscover)
	require.NoError(t, err)
	klog.Flush()

	require.Equal(t, 2, ibnetdiscover.runs)
	leaf := root.Vertices["S-leaf"]
	require.NotNil(t, leaf)
	require.Len(t, leaf.Vertices, 2)
	require.NotContains(t, logs.String(), "left out of the topology")
}

func TestGetIbTreeNoWarningWhenEveryNodeMatches(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ibnetdiscover IBNetDiscover
		wantLog       string
	}{
		{name: "every node matches", ibnetdiscover: &testIBNetDiscover{}},
		// The failed run and the missing output have their own warnings,
		// which say nothing about HCA node descriptions.
		{name: "ibnetdiscover fails", ibnetdiscover: &testIBNetDiscover{err: true}, wantLog: "failed to run ibnetdiscover"},
		{name: "output without topology", ibnetdiscover: &staticIBNetDiscover{output: "no topology here\n"}, wantLog: "Missing ibnetdiscover output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureKlog(t)

			_, err := getIbTree(context.TODO(), requestOf("b07-p1-dgx-07-c01", "b07-p1-dgx-07-c02"), tc.ibnetdiscover)
			require.NoError(t, err)
			klog.Flush()

			require.Contains(t, logs.String(), tc.wantLog)
			require.NotContains(t, logs.String(), "left out of the topology")
		})
	}
}
