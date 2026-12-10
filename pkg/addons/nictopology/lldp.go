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

package nictopology

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Neighbor is the LLDP neighbor of one host interface. Every field is optional:
// a neighbor may advertise no system name, chassis ID or port ID.
type Neighbor struct {
	SwitchName string
	ChassisID  *LLDPID
	PortID     *LLDPID
}

type lldpIDs []struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// ParseLLDP reads neighbor-bearing interfaces from lldpcli's JSON0 format.
// For each interface it keeps the remote chassis system name, the remote
// chassis ID and the remote port ID, each with the LLDP subtype it was
// advertised with. Conflicting values for one interface are ambiguous and fail
// the parse; IDs never replace a missing name.
func ParseLLDP(data []byte) (map[string]Neighbor, error) {
	var doc struct {
		LLDP []struct {
			Interfaces []struct {
				Name  string `json:"name"`
				Ports []struct {
					IDs lldpIDs `json:"id"`
				} `json:"port"`
				Chassis []struct {
					IDs   lldpIDs `json:"id"`
					Names []struct {
						Value string `json:"value"`
					} `json:"name"`
				} `json:"chassis"`
			} `json:"interface"`
		} `json:"lldp"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parsing LLDP JSON0 output: %w", err)
	}
	if doc.LLDP == nil {
		return nil, fmt.Errorf("parsing LLDP JSON0 output: missing lldp array")
	}
	neighbors := map[string]Neighbor{}
	for _, lldp := range doc.LLDP {
		for _, iface := range lldp.Interfaces {
			if iface.Name == "" {
				return nil, fmt.Errorf("LLDP interface has no name")
			}
			if len(iface.Chassis) == 0 && len(iface.Ports) == 0 {
				continue
			}
			n := neighbors[iface.Name]
			for _, chassis := range iface.Chassis {
				for _, name := range chassis.Names {
					value := strings.TrimSpace(name.Value)
					if value == "" {
						continue
					}
					if n.SwitchName != "" && n.SwitchName != value {
						return nil, fmt.Errorf("interface %q has conflicting LLDP switch names %q and %q", iface.Name, n.SwitchName, value)
					}
					n.SwitchName = value
				}
				var err error
				if n.ChassisID, err = mergeID(n.ChassisID, chassis.IDs, iface.Name, "chassis ID"); err != nil {
					return nil, err
				}
			}
			for _, port := range iface.Ports {
				var err error
				if n.PortID, err = mergeID(n.PortID, port.IDs, iface.Name, "port ID"); err != nil {
					return nil, err
				}
			}
			neighbors[iface.Name] = n
		}
	}
	return neighbors, nil
}

// mergeID folds advertised IDs into prev. Repeated identical IDs are
// deduplicated; a different ID for the same interface is ambiguous.
func mergeID(prev *LLDPID, ids lldpIDs, iface, what string) (*LLDPID, error) {
	for _, raw := range ids {
		id := normalizeLLDPID(raw.Type, raw.Value)
		if id == nil {
			continue
		}
		if prev != nil && *prev != *id {
			return nil, fmt.Errorf("interface %q has conflicting LLDP %ss %s and %s", iface, what, prev, id)
		}
		prev = id
	}
	return prev, nil
}

// normalizeLLDPID trims an advertised ID and lowercases MAC-address values so
// that the same address always compares equal. It returns nil for an empty value.
func normalizeLLDPID(typ, value string) *LLDPID {
	typ, value = strings.TrimSpace(typ), strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	if typ == "mac" {
		if mac, err := NormalizeMAC(value); err == nil {
			value = mac
		}
	}
	return &LLDPID{Type: typ, Value: value}
}

// Binding ties a host interface to its NIC PCI address, its MAC address and
// its optional LLDP neighbor identifiers.
type Binding struct {
	Interface  string
	PCI        string
	MACAddress string
	SwitchName string
	ChassisID  *LLDPID
	PortID     *LLDPID
}

// BindSwitches keeps PCI-backed NICs with LLDP neighbors and attaches their
// neighbor identifiers. Multiple NICs can share a switch, but cannot claim the
// same PCI key.
func BindSwitches(nics []Binding, neighbors map[string]Neighbor) ([]Binding, error) {
	var out []Binding
	pcis := map[string]string{}
	for _, nic := range nics {
		n, found := neighbors[nic.Interface]
		if !found {
			continue
		}
		if other, dup := pcis[nic.PCI]; dup {
			return nil, fmt.Errorf("interfaces %q and %q resolve to the same PCI function %s", other, nic.Interface, nic.PCI)
		}
		pcis[nic.PCI] = nic.Interface
		nic.SwitchName, nic.ChassisID, nic.PortID = n.SwitchName, n.ChassisID, n.PortID
		out = append(out, nic)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Interface < out[j].Interface })
	return out, nil
}
