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

package config

import (
	"fmt"
	"os"
	"time"

	"go.yaml.in/yaml/v3"
	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/files"
	"github.com/dsx-ai-factory/topograph/internal/k8s"
	"github.com/dsx-ai-factory/topograph/pkg/registry"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

type Config struct {
	NodeMetadata            *k8s.NodeMetadata `yaml:"nodeMetadata,omitempty"`
	HTTP                    Endpoint          `yaml:"http"`
	RequestAggregationDelay time.Duration     `yaml:"requestAggregationDelay"`
	Provider                topology.Provider `yaml:"-"` // decoded by UnmarshalYAML
	Engine                  topology.Engine   `yaml:"-"` // decoded by UnmarshalYAML
	PageSize                *int              `yaml:"pageSize,omitempty"`
	SSL                     *SSL              `yaml:"ssl,omitempty"`
	CredsPath               *string           `yaml:"credentialsPath,omitempty"`
	Env                     map[string]string `yaml:"env"`

	// derived
	Credentials map[string]any
}

type Endpoint struct {
	Port int  `yaml:"port"`
	SSL  bool `yaml:"ssl"`
}

type SSL struct {
	Cert   string `yaml:"cert"`
	Key    string `yaml:"key"`
	CaCert string `yaml:"ca_cert"`
}

// UnmarshalYAML decodes the config, accepting both layouts of provider/engine:
//
//	provider: {name: aws, params: {...}}   # nested (preferred)
//	provider: aws                          # legacy scalar
//	providerParams: {...}                  # legacy sibling params
//
// The nested form decodes straight into topology.Provider and topology.Engine.
// Legacy fields are normalized into it. Combining the nested mapping with the
// legacy sibling params key (even a null or empty one) is rejected as
// ambiguous, and so is provider.creds: credentials come from credentialsPath.
//
// Config is unmarshal-only: Provider and Engine are not emitted by yaml.Marshal.
func (cfg *Config) UnmarshalYAML(value *yaml.Node) error {
	// plain has Config's fields but not its methods, so decoding into it does
	// not call UnmarshalYAML again (which would recurse forever).
	type plain Config

	// aux decodes the provider/engine keys and their legacy params keys as raw
	// nodes, so their shape and presence can be inspected; every other key is
	// decoded into cfg through the inline plain.
	var aux struct {
		*plain         `yaml:",inline"`
		Provider       yaml.Node `yaml:"provider"`
		ProviderParams yaml.Node `yaml:"providerParams"`
		Engine         yaml.Node `yaml:"engine"`
		EngineParams   yaml.Node `yaml:"engineParams"`
	}

	// Point the embedded field at cfg so the decoder writes into cfg itself.
	aux.plain = (*plain)(cfg)

	if err := value.Decode(&aux); err != nil {
		return err
	}

	var err error
	cfg.Provider, err = decodeComponent("provider", &aux.Provider, &aux.ProviderParams, "providerParams",
		func(name string, params map[string]any) topology.Provider {
			return topology.Provider{Name: name, Params: params}
		})
	if err != nil {
		return err
	}
	if cfg.Provider.Creds != nil {
		return fmt.Errorf("line %d: provider.creds is not supported in the config file; use credentialsPath", aux.Provider.Line)
	}

	cfg.Engine, err = decodeComponent("engine", &aux.Engine, &aux.EngineParams, "engineParams",
		func(name string, params map[string]any) topology.Engine {
			return topology.Engine{Name: name, Params: params}
		})
	return err
}

// decodeComponent decodes a provider or engine entry into T. A mapping decodes
// directly into T; a legacy scalar and its sibling params key go through fromLegacy.
func decodeComponent[T any](key string, node, legacyParams *yaml.Node, legacyParamsKey string,
	fromLegacy func(name string, params map[string]any) T) (T, error) {

	var zero T
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}

	var name string
	switch {
	case node.Kind == yaml.MappingNode:
		// Nested form: decode into T via its yaml tags. The legacy params key
		// must be absent, otherwise it is unclear which params to use.
		if legacyParams.Kind != 0 {
			return zero, fmt.Errorf("line %d: ambiguous config: %s is a mapping, so %s must be set as %s.params",
				legacyParams.Line, key, legacyParamsKey, key)
		}
		var out T
		if err := node.Decode(&out); err != nil {
			return zero, fmt.Errorf("invalid %s: %w", key, err)
		}
		return out, nil

	case node.Kind == 0 || (node.Kind == yaml.ScalarNode && node.Tag == "!!null"):
		// Key absent or null: no name; only the legacy params key may apply.

	case node.Kind == yaml.ScalarNode:
		// Legacy form (eg: provider: aws): the scalar is the name.
		if err := node.Decode(&name); err != nil {
			return zero, fmt.Errorf("line %d: invalid %s: %w", node.Line, key, err)
		}

	default:
		// A sequence or other unsupported shape.
		return zero, fmt.Errorf("line %d: invalid %s: expected a name or a mapping with name and params", node.Line, key)
	}

	var params map[string]any
	if legacyParams.Kind != 0 {
		if err := legacyParams.Decode(&params); err != nil {
			return zero, fmt.Errorf("line %d: invalid %s: %w", legacyParams.Line, legacyParamsKey, err)
		}
	}
	return fromLegacy(name, params), nil
}

func NewFromFile(fname string) (*Config, error) {
	data, err := os.ReadFile(fname)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %v", fname, err)
	}

	var cfg Config
	err = yaml.Unmarshal(data, &cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s: %v", fname, err)
	}

	if err = cfg.validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (cfg *Config) validate() error {
	if err := cfg.NodeMetadata.Validate(); err != nil {
		return err
	}
	if cfg.PageSize != nil && *cfg.PageSize <= 0 {
		klog.Warningf("pageSize %d is invalid; using the provider default", *cfg.PageSize)
		cfg.PageSize = nil
	}

	if cfg.HTTP.Port == 0 {
		return fmt.Errorf("port is not set")
	}

	if cfg.Provider.Name != "" {
		_, ok := registry.Providers[cfg.Provider.Name]
		if !ok {
			return fmt.Errorf("unsupported provider %s", cfg.Provider.Name)
		}
	}

	if cfg.Engine.Name != "" {
		_, ok := registry.Engines[cfg.Engine.Name]
		if !ok {
			return fmt.Errorf("unsupported engine %s", cfg.Engine.Name)
		}
	}

	if cfg.RequestAggregationDelay == 0 {
		return fmt.Errorf("requestAggregationDelay is not set")
	}

	if cfg.HTTP.SSL {
		if cfg.SSL == nil {
			return fmt.Errorf("missing ssl section")
		}
		if err := files.Validate(cfg.SSL.Cert, "server certificate"); err != nil {
			return err
		}
		if err := files.Validate(cfg.SSL.Key, "server key"); err != nil {
			return err
		}
		if err := files.Validate(cfg.SSL.CaCert, "CA certificate"); err != nil {
			return err
		}
	}

	return cfg.readCredentials()
}

func (cfg *Config) UpdateEnv() (err error) {
	for env, val := range cfg.Env {
		if env == "PATH" { // special case for PATH env var
			err = os.Setenv("PATH", fmt.Sprintf("%s:%s", os.Getenv("PATH"), val))
		} else {
			err = os.Setenv(env, val)
		}
		if err != nil {
			return fmt.Errorf("failed to set %q environment variable: %v", env, err)
		}
		klog.Infof("Updated env %s=%s", env, os.Getenv(env))
	}

	return
}

func (cfg *Config) readCredentials() error {
	if cfg.CredsPath == nil {
		return nil
	}
	if err := files.Validate(*cfg.CredsPath, "API credentials"); err != nil {
		return err
	}

	data, err := os.ReadFile(*cfg.CredsPath)
	if err != nil {
		return err
	}

	return yaml.Unmarshal(data, &cfg.Credentials)
}
