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

package ib

import (
	"testing"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// FuzzGenerateTopologyConfig feeds arbitrary ibnetdiscover output through the
// parser and tree builder, which must never panic.
func FuzzGenerateTopologyConfig(f *testing.F) {
	f.Add([]byte(`Switch 36 "S-1" # "MF0;sw1:SX/U1" enhanced port 0 lid 1
[1] "H-2"[1](abc) # "node1 mlx5_0" lid 2
[2] "S-3"[1] # "MF0;sw2:SX/U1" lid 3

Switch 36 "S-3" # "MF0;sw2:SX/U1" enhanced port 0 lid 3
[1] "S-1"[2] # "MF0;sw1:SX/U1" lid 1

Ca 1 "H-2" # "node1 mlx5_0"
`))
	f.Add([]byte("# comment only\n\n"))
	instances := []topology.ComputeInstances{
		{Instances: map[string]string{"node1": "node1", "node2.example.com": "node2"}},
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = GenerateTopologyConfig(data, instances)
	})
}
