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

// ibnetdiscover output of one leaf switch where the HCAs of node-b and node-d
// still have the node description set by the adapter firmware, which names the
// adapter and not the host.
const firmwareDescOutput = `#
# Topology file: generated on Wed Aug  6 16:11:23 2025
#

Switch	5 "S-leaf"		# "MF0;leaf:MQM9700/U1" enhanced port 0 lid 2 lmc 0
[1]	"H-a"[1]		# "node-a mlx5_0" lid 4 4xNDR
[2]	"H-b"[1]		# "MT4129 ConnectX7   Mellanox Technologies" lid 5 4xNDR
[3]	"H-c"[1]		# "node-c mlx5_0" lid 6 4xNDR
[4]	"H-d"[1]		# "MT4129 ConnectX7   Mellanox Technologies" lid 7 4xNDR

Ca	1 "H-a"		# "node-a mlx5_0"
[1](a)	"S-leaf"[1]		# "MF0;leaf:MQM9700/U1" lid 2 4xNDR

Ca	1 "H-b"		# "MT4129 ConnectX7   Mellanox Technologies"
[1](b)	"S-leaf"[2]		# "MF0;leaf:MQM9700/U1" lid 2 4xNDR

Ca	1 "H-c"		# "node-c mlx5_0"
[1](c)	"S-leaf"[3]		# "MF0;leaf:MQM9700/U1" lid 2 4xNDR

Ca	1 "H-d"		# "MT4129 ConnectX7   Mellanox Technologies"
[1](d)	"S-leaf"[4]		# "MF0;leaf:MQM9700/U1" lid 2 4xNDR
`

func TestGetIbTreeWarnsAboutNodesWithoutHostNameHCA(t *testing.T) {
	logs := captureKlog(t)
	instances := map[string]string{}
	for _, name := range []string{"node-a", "node-b", "node-c", "node-d"} {
		instances[name] = name
	}
	cis := []topology.ComputeInstances{{Region: "on-prem", Instances: instances}}

	root, err := getIbTree(context.TODO(), cis, &staticIBNetDiscover{output: firmwareDescOutput})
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

func TestGetIbTreeNoWarningWhenEveryNodeMatches(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ibnetdiscover IBNetDiscover
	}{
		{name: "every node matches", ibnetdiscover: &testIBNetDiscover{}},
		// The failed run has its own warning; it says nothing about HCA node descriptions.
		{name: "ibnetdiscover fails", ibnetdiscover: &testIBNetDiscover{err: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureKlog(t)
			cis := []topology.ComputeInstances{{
				Region:    "on-prem",
				Instances: map[string]string{"b07-p1-dgx-07-c01": "b07-p1-dgx-07-c01", "b07-p1-dgx-07-c02": "b07-p1-dgx-07-c02"},
			}}

			_, err := getIbTree(context.TODO(), cis, tc.ibnetdiscover)
			require.NoError(t, err)
			klog.Flush()

			require.NotContains(t, logs.String(), "left out of the topology")
		})
	}
}
