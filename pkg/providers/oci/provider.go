// SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package oci

import (
	"context"

	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type baseProvider struct {
	trimTiers int
}

// Engine support

// groupInstances joins the given instance-to-node map with the region of each
// node, and returns the instances grouped by region.
func groupInstances(ctx context.Context, i2n map[string]string, nodes []string) ([]topology.ComputeInstances, error) {
	nodeRegions, err := getRegions(ctx, nodes)
	if err != nil {
		return nil, err
	}

	return providers.GroupRequestedByRegion(nodes, i2n, nodeRegions)
}
