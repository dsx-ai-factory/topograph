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

// Package nictopology implements the nic-topology node-metadata plugin.
//
// The plugin joins two node-local sources, LLDP neighbors (optional switch
// names) and the host PCI topology (which GPU is closest to each NIC),
// and publishes one NodeNICTopology custom resource per Node. It is
// independent of the topology provider and of topology.Graph.
package nictopology

import (
	"fmt"
	"net"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// PluginName is the value of the PluginLabel on every resource the plugin manages.
	PluginName = "nic-topology"

	Group    = "topograph.run"
	Version  = "v1alpha1"
	Kind     = "NodeNICTopology"
	Resource = "nodenictopologies"

	PluginLabel      = "topograph.run/node-metadata-plugin"
	NodeUIDLabel     = "topograph.run/node-uid"
	NodeNameAnnot    = "topograph.run/node-name"
	InstanceLabel    = "app.kubernetes.io/instance"
	ManagedByLabel   = "app.kubernetes.io/managed-by"
	ManagedByValue   = "topograph"
	resourceNamePref = "node-"
)

// GVR identifies the NodeNICTopology resource.
var GVR = schema.GroupVersionResource{Group: Group, Version: Version, Resource: Resource}

// Mapping modes.
const (
	ModeDataDirect = "data-direct"
	ModeNIC        = "nic"
	ModeNone       = "none"
)

// ResourceName returns the name of the mapping resource of the Node with the given UID.
func ResourceName(nodeUID string) string { return resourceNamePref + nodeUID }

// Path ranks, closest first. NV# links are GPU-to-GPU only and never rank a NIC.
var pathRanks = map[string]int{"PIX": 0, "PXB": 1, "PHB": 2, "NODE": 3, "SYS": 4}

// ValidPathRank reports whether p is a NIC-to-GPU path category.
func ValidPathRank(p string) bool { _, ok := pathRanks[p]; return ok }

// GPU is a stable GPU identity.
type GPU struct {
	UUID       string `json:"uuid"`
	PCIAddress string `json:"pciAddress"`
}

// LLDPID is an identifier advertised by an LLDP neighbor, with the subtype it
// was advertised with as lldpcli reports it (for example mac, ifname or local).
type LLDPID struct {
	Type  string `json:"type,omitempty"`
	Value string `json:"value"`
}

func (id *LLDPID) String() string {
	if id == nil {
		return "<none>"
	}
	if id.Type == "" {
		return id.Value
	}
	return id.Type + ":" + id.Value
}

// NormalizeMAC returns a hardware address in lowercase colon-separated form.
func NormalizeMAC(s string) (string, error) {
	mac, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil {
		return "", fmt.Errorf("invalid MAC address %q: %w", s, err)
	}
	return mac.String(), nil
}

// NICMapping is the mapping record of one NIC.
type NICMapping struct {
	Interface       string  `json:"interface"`
	MACAddress      string  `json:"macAddress,omitempty"`
	SwitchName      string  `json:"switchName,omitempty"`
	SwitchChassisID *LLDPID `json:"switchChassisId,omitempty"`
	SwitchPortID    *LLDPID `json:"switchPortId,omitempty"`
	TopologyTarget  string  `json:"topologyTarget,omitempty"`
	MappingMode     string  `json:"mappingMode"`
	BestPath        string  `json:"bestPath,omitempty"`
	BestGPUs        []GPU   `json:"bestGpus"`
}

// Sources records when each input was collected (RFC 3339).
type Sources struct {
	LLDP        string `json:"lldp"`
	PCITopology string `json:"pciTopology,omitempty"`
}

// Status is the observed mapping of one Node. NICs is keyed by normalized host
// PCI address.
type Status struct {
	Sources Sources               `json:"sources"`
	NICs    map[string]NICMapping `json:"nics"`
}

// Validate enforces the cross-field invariants that the CRD schema cannot.
func (s *Status) Validate() error {
	for pci, n := range s.NICs {
		norm, err := NormalizePCI(pci)
		if err != nil || norm != pci {
			return fmt.Errorf("nics key %q is not a normalized PCI address", pci)
		}
		if n.Interface == "" {
			return fmt.Errorf("nic %s: interface is required", pci)
		}
		if n.MACAddress != "" {
			if mac, err := NormalizeMAC(n.MACAddress); err != nil || mac != n.MACAddress {
				return fmt.Errorf("nic %s: macAddress %q is not a normalized MAC address", pci, n.MACAddress)
			}
		}
		for what, id := range map[string]*LLDPID{"switchChassisId": n.SwitchChassisID, "switchPortId": n.SwitchPortID} {
			if id != nil && id.Value == "" {
				return fmt.Errorf("nic %s: %s requires a value", pci, what)
			}
		}
		switch n.MappingMode {
		case ModeNone:
			if n.TopologyTarget != "" || n.BestPath != "" || len(n.BestGPUs) != 0 {
				return fmt.Errorf("nic %s: mappingMode none must not carry a target, path or GPUs", pci)
			}
		case ModeNIC, ModeDataDirect:
			if n.TopologyTarget == "" || !ValidPathRank(n.BestPath) || len(n.BestGPUs) == 0 {
				return fmt.Errorf("nic %s: mappingMode %s requires topologyTarget, a valid bestPath and bestGpus", pci, n.MappingMode)
			}
		default:
			return fmt.Errorf("nic %s: unknown mappingMode %q", pci, n.MappingMode)
		}
		if !slices.IsSortedFunc(n.BestGPUs, func(a, b GPU) int { return compareStr(a.UUID, b.UUID) }) {
			return fmt.Errorf("nic %s: bestGpus must be sorted by UUID", pci)
		}
		for _, g := range n.BestGPUs {
			if g.UUID == "" || g.PCIAddress == "" {
				return fmt.Errorf("nic %s: bestGpus entries need uuid and pciAddress", pci)
			}
		}
	}
	return nil
}

// sameMapping reports whether two statuses carry the same mapping, ignoring
// the collection timestamps.
func sameMapping(a, b Status) bool {
	if len(a.NICs) != len(b.NICs) {
		return false
	}
	for k, av := range a.NICs {
		bv, ok := b.NICs[k]
		if !ok || av.Interface != bv.Interface || av.MACAddress != bv.MACAddress || av.SwitchName != bv.SwitchName ||
			!sameID(av.SwitchChassisID, bv.SwitchChassisID) || !sameID(av.SwitchPortID, bv.SwitchPortID) ||
			av.TopologyTarget != bv.TopologyTarget || av.MappingMode != bv.MappingMode ||
			av.BestPath != bv.BestPath || !slices.Equal(av.BestGPUs, bv.BestGPUs) {
			return false
		}
	}
	return true
}

func sameID(a, b *LLDPID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func compareStr(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
