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

package slurm

import "testing"

// FuzzParsePartitionNodes feeds arbitrary `scontrol show partition` output to
// the node list parser, which must never panic.
func FuzzParsePartitionNodes(f *testing.F) {
	f.Add("PartitionName=p Nodes=dgx[0001-0010],dgx[0021-0030] State=UP")
	f.Add("PartitionName=p Nodes=node8,node[09-10] State=UP")
	f.Add("PartitionName=p Nodes=NONE")
	f.Add("PartitionName=p State=UP")
	f.Fuzz(func(t *testing.T, data string) {
		_, _ = parsePartitionNodes("p", data)
	})
}
