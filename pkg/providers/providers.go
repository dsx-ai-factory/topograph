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

package providers

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/cluset"
	"github.com/dsx-ai-factory/topograph/internal/component"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/internal/httpreq"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type Provider interface {
	GenerateTopologyConfig(ctx context.Context, pageSize *int, instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error)
}

type Config struct {
	Creds  map[string]any
	Params map[string]any
}
type NamedLoader = component.NamedLoader[Provider, Config]
type Loader = component.Loader[Provider, Config]
type Registry component.Registry[Provider, Config]

func NewRegistry(namedLoaders ...NamedLoader) Registry {
	return Registry(component.NewRegistry(namedLoaders...))
}

func (r Registry) Get(name string) (Loader, *httperr.Error) {
	loader, ok := r[name]
	if !ok {
		return nil, httperr.NewError(http.StatusBadRequest, fmt.Sprintf("unsupported provider %q", name))
	}

	return loader, nil
}

func HttpReq(ctx context.Context, method, url string, headers map[string]string) (string, error) {
	reqFunc := httpreq.GetRequestFunc(ctx, method, headers, nil, nil, url)
	data, err := httpreq.DoRequestWithRetries(reqFunc, false)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// GroupByRegion joins a map of compute instance IDs to node names with a map of
// node names to regions, and returns the instances grouped by region. Nodes
// without a known region are skipped.
func GroupByRegion(i2n, nodeRegions map[string]string) []topology.ComputeInstances {
	// regions maps region name to the corresponding index in "cis"
	regions := make(map[string]int)
	cis := []topology.ComputeInstances{}

	for instance, node := range i2n {
		region, ok := nodeRegions[node]
		if !ok {
			klog.Warningf("Failed to find region for node %s", node)
			continue
		}
		indx, ok := regions[region]
		if !ok {
			indx = len(regions)
			regions[region] = indx
			cis = append(cis, topology.ComputeInstances{
				Region:    region,
				Instances: map[string]string{instance: node},
			})
		} else {
			cis[indx].Instances[instance] = node
		}
	}
	klog.V(4).Infof("Detected regions: %v", regions)

	return cis
}

// NodeLookup resolves a per-node mapping for the given nodes.
type NodeLookup func(ctx context.Context, nodes []string) (map[string]string, error)

// GetNodeInstancesByRegion builds the instance-to-node map and the node-to-region
// map with the given lookups, and returns the instances grouped by region.
func GetNodeInstancesByRegion(ctx context.Context, nodes []string,
	instanceToNode, nodeToRegion NodeLookup) ([]topology.ComputeInstances, error) {

	i2n, err := instanceToNode(ctx, nodes)
	if err != nil {
		return nil, err
	}

	nodeRegions, err := nodeToRegion(ctx, nodes)
	if err != nil {
		return nil, err
	}

	return GroupRequestedByRegion(nodes, i2n, nodeRegions)
}

// GroupRequestedByRegion groups the instances of the requested nodes by region,
// like GroupByRegion. It skips every requested node without an instance ID or a
// region, and logs one warning that names them: a node that is down or powered
// off is expected at fleet scale and must not block the topology of the rest.
// It returns an error only when no requested node has both, so that the caller
// fails the request and keeps its existing topology instead of writing an
// empty one.
func GroupRequestedByRegion(nodes []string, i2n, nodeRegions map[string]string) ([]topology.ComputeInstances, error) {
	found := make(map[string]bool, len(i2n))
	for _, node := range i2n {
		found[node] = true
	}

	var missing []string
	for _, node := range nodes {
		if _, ok := nodeRegions[node]; !ok || !found[node] {
			missing = append(missing, node)
		}
	}
	if len(missing) != 0 {
		msg := fmt.Sprintf("failed to read instance ID or region for %d of %d nodes: %s",
			len(missing), len(nodes), strings.Join(cluset.Compact(missing), ","))
		if len(missing) == len(nodes) {
			return nil, errors.New(msg)
		}
		klog.Warningf("Skipping nodes: %s", msg)
	}

	return GroupByRegion(i2n, nodeRegions), nil
}

// SelfNamedInstances returns a single region holding the given nodes, where each
// node name doubles as its own instance ID.
func SelfNamedInstances(nodes []string, region string) []topology.ComputeInstances {
	if len(nodes) == 0 {
		return []topology.ComputeInstances{}
	}
	instances := make(map[string]string, len(nodes))
	for _, node := range nodes {
		instances[node] = node
	}
	return []topology.ComputeInstances{{Region: region, Instances: instances}}
}

func ParseInstanceOutput(buff *bytes.Buffer) (map[string]string, error) {
	return ParsePdshOutput(buff, false)
}

func ParsePdshOutput(buff *bytes.Buffer, direct bool) (map[string]string, error) {
	res := make(map[string]string)
	scanner := bufio.NewScanner(buff)
	for scanner.Scan() {
		arr := strings.Split(scanner.Text(), ": ")
		if len(arr) == 2 {
			node, attr := arr[0], arr[1]
			klog.V(4).Infof("Node name: %q Attribute: %q", node, attr)
			if strings.TrimSpace(attr) == "" {
				// The remote command printed nothing, for example because the metadata
				// request failed. Do not map the node to an empty value.
				klog.Warningf("Node %q returned an empty value", node)
				continue
			}
			if direct {
				res[node] = attr
			} else {
				res[attr] = node
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return res, nil
}

func ReadFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read %s: %v", path, err)
	}

	return string(data), nil
}

func GetTrimTiers(params map[string]any) (int, error) {
	v, ok := params[topology.KeyTrimTiers]
	if !ok || v == nil {
		return 0, nil
	}

	var trimTiers int
	switch val := v.(type) {
	case int:
		trimTiers = val
	case float64:
		trimTiers = int(val)
	default:
		return 0, fmt.Errorf("invalid '%s' value '%v': unsupported type %T", topology.KeyTrimTiers, v, v)
	}

	// support up to 2 trimmed tiers: core and spine
	if trimTiers < 0 || trimTiers > 2 {
		return 0, fmt.Errorf("invalid '%s' value '%v': must be an integer between 0 and 2", topology.KeyTrimTiers, v)
	}

	return trimTiers, nil
}

// GetIMDSURL returns the optional provider-level override for the Instance
// Metadata Service URL. It returns an empty string when unset, leaving the
// caller to fall back to its provider-specific default.
func GetIMDSURL(params map[string]any) (string, error) {
	v, ok := params[topology.KeyIMDSURL]
	if !ok || v == nil {
		return "", nil
	}

	url, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("invalid '%s' value '%v': unsupported type %T", topology.KeyIMDSURL, v, v)
	}

	return url, nil
}
