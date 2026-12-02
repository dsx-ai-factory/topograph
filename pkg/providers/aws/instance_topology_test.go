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

package aws

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type captureEC2Client struct {
	requests       []*ec2.DescribeInstanceTopologyInput
	failOnCall     int
	failErr        error
	responsePage   int
	emptyNextToken bool
	injectNilID    bool
	onCall         func(callNum int)
	regionTopology map[string]types.InstanceTopology
}

func (c *captureEC2Client) DescribeInstanceTopology(ctx context.Context, params *ec2.DescribeInstanceTopologyInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstanceTopologyOutput, error) {
	reqCopy := *params
	if params.InstanceIds != nil {
		reqCopy.InstanceIds = slices.Clone(params.InstanceIds)
	}
	if params.NextToken != nil {
		tok := *params.NextToken
		reqCopy.NextToken = &tok
	}
	c.requests = append(c.requests, &reqCopy)
	callNum := len(c.requests)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.onCall != nil {
		c.onCall(callNum)
	}
	if c.failOnCall > 0 && callNum == c.failOnCall {
		return nil, c.failErr
	}

	start := 0
	if params.NextToken != nil {
		offset, err := strconv.Atoi(*params.NextToken)
		if err != nil {
			return nil, fmt.Errorf("invalid NextToken %q: %w", *params.NextToken, err)
		}
		start = offset
	}
	end := len(params.InstanceIds)
	var nextToken *string
	if c.responsePage > 0 && start+c.responsePage < end {
		end = start + c.responsePage
		tok := strconv.Itoa(end)
		nextToken = &tok
	} else if c.emptyNextToken {
		nextToken = aws.String("")
	}

	out := &ec2.DescribeInstanceTopologyOutput{NextToken: nextToken}
	if c.injectNilID && start == 0 {
		out.Instances = append(out.Instances, types.InstanceTopology{
			AvailabilityZone: aws.String("us-west-2a"),
			NetworkNodes:     []string{"nn-core", "nn-spine", "nn-malformed"},
		})
	}
	for _, id := range params.InstanceIds[start:end] {
		if rec, ok := c.regionTopology[id]; ok {
			out.Instances = append(out.Instances, rec)
		}
	}
	return out, nil
}

func makeRegionTopology(count int) (map[string]string, map[string]types.InstanceTopology) {
	instances := make(map[string]string, count)
	regionTopo := make(map[string]types.InstanceTopology, count)
	for i := range count {
		id := fmt.Sprintf("i-%04d", i)
		instances[id] = fmt.Sprintf("node-%04d", i)
		regionTopo[id] = types.InstanceTopology{
			InstanceId:       aws.String(id),
			AvailabilityZone: aws.String("us-west-2a"),
			NetworkNodes:     []string{"nn-core", "nn-spine", fmt.Sprintf("nn-leaf-%d", i/32)},
		}
	}
	return instances, regionTopo
}

func TestGenerateRegionInstanceTopologyChunking(t *testing.T) {
	testCases := []struct {
		name               string
		instanceCount      int
		pageSize           *int
		expectedBatchSizes []int
	}{
		{
			name:               "zero instances issues no EC2 calls",
			instanceCount:      0,
			expectedBatchSizes: nil,
		},
		{
			name:               "exact 100 cap uses one targeted request",
			instanceCount:      100,
			expectedBatchSizes: []int{100},
		},
		{
			name:               "101 instances splits into two targeted batches instead of scanning region",
			instanceCount:      101,
			expectedBatchSizes: []int{100, 1},
		},
		{
			name:               "250 instances with default page size splits into three batches",
			instanceCount:      250,
			expectedBatchSizes: []int{100, 100, 50},
		},
		{
			name:               "custom page size below 100 controls batch size",
			instanceCount:      128,
			pageSize:           new(25),
			expectedBatchSizes: []int{25, 25, 25, 25, 25, 3},
		},
		{
			name:               "custom page size above 100 is clamped to AWS InstanceIds cap",
			instanceCount:      150,
			pageSize:           new(500),
			expectedBatchSizes: []int{100, 50},
		},
		{
			name:               "zero page size falls back to default cap",
			instanceCount:      150,
			pageSize:           new(0),
			expectedBatchSizes: []int{100, 50},
		},
		{
			name:               "negative page size falls back to default cap",
			instanceCount:      150,
			pageSize:           new(-10),
			expectedBatchSizes: []int{100, 50},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			instances, regionTopo := makeRegionTopology(tc.instanceCount)
			// Populate extra unrelated instances in the same region to prove they are never requested or returned.
			for i := range 50 {
				extraID := fmt.Sprintf("i-unrelated-%04d", i)
				regionTopo[extraID] = types.InstanceTopology{
					InstanceId:       aws.String(extraID),
					AvailabilityZone: aws.String("us-west-2a"),
					NetworkNodes:     []string{"nn-core", "nn-spine", "nn-unrelated"},
				}
			}

			ec2Client := &captureEC2Client{regionTopology: regionTopo}
			provider := New(func(_ string, pageSize *int) (*Client, error) {
				return &Client{
					ec2:      ec2Client,
					pageSize: setPageSize(pageSize),
				}, nil
			}, 0)

			topo, httpErr := provider.generateInstanceTopology(context.Background(), tc.pageSize, []topology.ComputeInstances{
				{
					Region:    "us-west-2",
					Instances: instances,
				},
			})
			require.Nil(t, httpErr)
			require.Equal(t, tc.instanceCount, topo.Len())

			require.Len(t, ec2Client.requests, len(tc.expectedBatchSizes))
			seen := make(map[string]struct{}, tc.instanceCount)
			for i, req := range ec2Client.requests {
				require.Nil(t, req.MaxResults, "request %d must not combine InstanceIds with MaxResults or fall back to full scan", i)
				require.Nil(t, req.NextToken, "request %d must not set NextToken when response is unpaginated", i)
				require.Len(t, req.InstanceIds, tc.expectedBatchSizes[i], "request %d batch size mismatch", i)
				for _, id := range req.InstanceIds {
					_, wanted := instances[id]
					require.True(t, wanted, "requested unexpected instance ID %q", id)
					_, dup := seen[id]
					require.False(t, dup, "duplicate instance ID %q across batches", id)
					seen[id] = struct{}{}
				}
			}
			require.Len(t, seen, tc.instanceCount)
		})
	}
}

func TestGenerateRegionInstanceTopologyPaginatesWithinBatch(t *testing.T) {
	instances, regionTopo := makeRegionTopology(105)
	ec2Client := &captureEC2Client{
		regionTopology: regionTopo,
		responsePage:   DEFAULT_MAX_RESULTS, // EC2 default 20 items per page
	}
	provider := New(func(_ string, pageSize *int) (*Client, error) {
		return &Client{
			ec2:      ec2Client,
			pageSize: setPageSize(pageSize),
		}, nil
	}, 0)

	topo, httpErr := provider.generateInstanceTopology(context.Background(), nil, []topology.ComputeInstances{
		{
			Region:    "us-west-2",
			Instances: instances,
		},
	})
	require.Nil(t, httpErr)
	require.Equal(t, 105, topo.Len())

	// Batch 1 (100 IDs): 5 pages of 20; Batch 2 (5 IDs): 1 page of 5.
	require.Len(t, ec2Client.requests, 6)
	expectedTokens := []*string{nil, aws.String("20"), aws.String("40"), aws.String("60"), aws.String("80"), nil}
	for i, req := range ec2Client.requests {
		require.Nil(t, req.MaxResults, "request %d must never set MaxResults alongside InstanceIds", i)
		require.Equal(t, expectedTokens[i], req.NextToken, "request %d NextToken mismatch", i)
		if i < 5 {
			require.Len(t, req.InstanceIds, 100, "batch 1 follow-up page %d must keep its InstanceIds", i)
		} else {
			require.Len(t, req.InstanceIds, 5, "batch 2 must request remaining 5 InstanceIds")
		}
	}
}

func TestGenerateRegionInstanceTopologyPaginationErrorStopsMidBatch(t *testing.T) {
	instances, regionTopo := makeRegionTopology(105)
	ec2Client := &captureEC2Client{
		regionTopology: regionTopo,
		responsePage:   DEFAULT_MAX_RESULTS,
		failOnCall:     2,
		failErr:        errors.New("RequestLimitExceeded"),
	}
	provider := New(func(_ string, pageSize *int) (*Client, error) {
		return &Client{
			ec2:      ec2Client,
			pageSize: setPageSize(pageSize),
		}, nil
	}, 0)

	_, httpErr := provider.generateInstanceTopology(context.Background(), nil, []topology.ComputeInstances{
		{
			Region:    "us-west-2",
			Instances: instances,
		},
	})
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusBadGateway, httpErr.Code())
	require.ErrorContains(t, httpErr, "failed to describe instance topology: RequestLimitExceeded")
	require.Len(t, ec2Client.requests, 2, "must stop immediately when a follow-up page fails")
	require.Equal(t, aws.String("20"), ec2Client.requests[1].NextToken)
}

func TestGenerateRegionInstanceTopologyEmptyNextTokenTerminates(t *testing.T) {
	instances, regionTopo := makeRegionTopology(5)
	ec2Client := &captureEC2Client{
		regionTopology: regionTopo,
		emptyNextToken: true,
	}
	provider := New(func(_ string, pageSize *int) (*Client, error) {
		return &Client{
			ec2:      ec2Client,
			pageSize: setPageSize(pageSize),
		}, nil
	}, 0)

	topo, httpErr := provider.generateInstanceTopology(context.Background(), nil, []topology.ComputeInstances{
		{
			Region:    "us-west-2",
			Instances: instances,
		},
	})
	require.Nil(t, httpErr)
	require.Equal(t, 5, topo.Len())
	require.Len(t, ec2Client.requests, 1, "empty-string NextToken must terminate the batch loop without looping")
}

func TestGenerateRegionInstanceTopologyBatchErrorStopsEarly(t *testing.T) {
	instances, regionTopo := makeRegionTopology(250)
	ec2Client := &captureEC2Client{
		regionTopology: regionTopo,
		failOnCall:     2,
		failErr:        errors.New("RequestLimitExceeded"),
	}
	provider := New(func(_ string, pageSize *int) (*Client, error) {
		return &Client{
			ec2:      ec2Client,
			pageSize: setPageSize(pageSize),
		}, nil
	}, 0)

	_, httpErr := provider.generateInstanceTopology(context.Background(), nil, []topology.ComputeInstances{
		{
			Region:    "us-west-2",
			Instances: instances,
		},
	})
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusBadGateway, httpErr.Code())
	require.ErrorContains(t, httpErr, "failed to describe instance topology: RequestLimitExceeded")
	require.Len(t, ec2Client.requests, 2, "must stop immediately when a batch fails")
}

func TestGenerateRegionInstanceTopologyContextCancellationStopsBetweenBatches(t *testing.T) {
	instances, regionTopo := makeRegionTopology(250)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ec2Client := &captureEC2Client{
		regionTopology: regionTopo,
		onCall: func(callNum int) {
			if callNum == 1 {
				cancel()
			}
		},
	}
	provider := New(func(_ string, pageSize *int) (*Client, error) {
		return &Client{
			ec2:      ec2Client,
			pageSize: setPageSize(pageSize),
		}, nil
	}, 0)

	_, httpErr := provider.generateInstanceTopology(ctx, nil, []topology.ComputeInstances{
		{
			Region:    "us-west-2",
			Instances: instances,
		},
	})
	require.NotNil(t, httpErr)
	require.Equal(t, http.StatusBadGateway, httpErr.Code())
	require.ErrorContains(t, httpErr, context.Canceled.Error())
	require.Len(t, ec2Client.requests, 2, "must observe cancelled context on batch 2 and not issue batch 3")
}

func TestGenerateRegionInstanceTopologySkipsNilInstanceID(t *testing.T) {
	instances, regionTopo := makeRegionTopology(3)
	ec2Client := &captureEC2Client{
		regionTopology: regionTopo,
		injectNilID:    true,
	}
	provider := New(func(_ string, pageSize *int) (*Client, error) {
		return &Client{
			ec2:      ec2Client,
			pageSize: setPageSize(pageSize),
		}, nil
	}, 0)

	topo, httpErr := provider.generateInstanceTopology(context.Background(), nil, []topology.ComputeInstances{
		{
			Region:    "us-west-2",
			Instances: instances,
		},
	})
	require.Nil(t, httpErr)
	require.Equal(t, 3, topo.Len(), "valid records must be retained while malformed nil-ID record is skipped")
}
