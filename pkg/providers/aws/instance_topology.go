// SPDX-FileCopyrightText: Copyright (c) 2024-2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package aws

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// AWS DescribeInstanceTopology accepts at most 100 explicit InstanceIds per call
// and does not allow combining InstanceIds with MaxResults. Explicit-ID responses
// may still be paginated via NextToken (EC2 defaults to 20 items per page).
const maxInstanceIDsPerRequest = 100

var defaultPageSize int32 = maxInstanceIDsPerRequest

func (p *baseProvider) generateInstanceTopology(ctx context.Context, pageSize *int, cis []topology.ComputeInstances) (*topology.ClusterTopology, *httperr.Error) {
	topo := topology.NewClusterTopology()

	for _, ci := range cis {
		if err := p.generateRegionInstanceTopology(ctx, pageSize, &ci, topo); err != nil {
			return nil, err
		}
	}

	return topo, nil
}

func (p *baseProvider) generateRegionInstanceTopology(ctx context.Context, pageSize *int, ci *topology.ComputeInstances, topo *topology.ClusterTopology) *httperr.Error {
	if len(ci.Region) == 0 {
		return httperr.NewError(http.StatusBadRequest, "must specify region")
	}
	// Preserve existing API contract: an empty ci.Instances map previously filtered
	// out all returned records and produced an empty topology, so skip EC2 calls.
	if len(ci.Instances) == 0 {
		return nil
	}
	klog.Infof("Getting instance topology for %s region", ci.Region)

	client, err := p.clientFactory(ci.Region, pageSize)
	if err != nil {
		return httperr.NewError(http.StatusBadGateway,
			fmt.Sprintf("failed to get client: %v", err))
	}
	if client.credentials != nil {
		if _, err := client.credentials.Retrieve(ctx); err != nil {
			return httperr.NewError(http.StatusBadGateway,
				fmt.Sprintf("failed to retrieve AWS credentials: %v", err))
		}
	}

	instanceIDs := make([]string, 0, len(ci.Instances))
	for instanceID := range ci.Instances {
		instanceIDs = append(instanceIDs, instanceID)
	}

	batchSize := instanceBatchSize(client.PageSize())
	klog.Infof("Getting instance topology for %d instances in batches of up to %d", len(instanceIDs), batchSize)

	var batchNum, total int
	for batch := range slices.Chunk(instanceIDs, batchSize) {
		batchNum++
		input := &ec2.DescribeInstanceTopologyInput{
			InstanceIds: batch,
		}
		var page int
		for {
			page++
			klog.V(4).Infof("Starting batch %d page %d (%d instances)", batchNum, page, len(batch))
			start := time.Now()
			output, err := client.ec2.DescribeInstanceTopology(ctx, input)
			duration := time.Since(start).Seconds()
			if err != nil {
				apiLatency.WithLabelValues(ci.Region, "Error").Observe(duration)
				return httperr.NewError(http.StatusBadGateway,
					fmt.Sprintf("failed to describe instance topology: %v", err))
			}
			apiLatency.WithLabelValues(ci.Region, "Success").Observe(duration)
			total += len(output.Instances)
			for _, elem := range output.Instances {
				if elem.InstanceId == nil {
					continue
				}
				topo.Append(convert(&elem))
			}
			klog.V(4).Infof("Received instance topology for %d nodes; processed %d; selected %d", len(output.Instances), total, topo.Len())

			if output.NextToken == nil || *output.NextToken == "" {
				break
			}
			input.NextToken = output.NextToken
		}
	}

	return nil
}

func instanceBatchSize(pageSize *int32) int {
	size := int(aws.ToInt32(pageSize))
	if size <= 0 || size > maxInstanceIDsPerRequest {
		return maxInstanceIDsPerRequest
	}
	return size
}

func convert(inst *types.InstanceTopology) *topology.InstanceTopology {
	topo := &topology.InstanceTopology{
		InstanceID:  *inst.InstanceId,
		FabricTiers: topology.RootFirstFabricTiers(inst.NetworkNodes...),
	}
	if inst.CapacityBlockId != nil {
		topo.XclrDomainID = *inst.CapacityBlockId
	}
	return topo
}

func setPageSize(val *int) int32 {
	if val == nil {
		return defaultPageSize
	}

	return int32(*val)
}
