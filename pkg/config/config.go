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
	"bytes"
	"errors"
	"fmt"
	"io"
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
	Provider                topology.Provider `yaml:"provider,omitempty"` // creds are not accepted here; use CredsPath
	Engine                  topology.Engine   `yaml:"engine,omitempty"`
	PageSize                *int              `yaml:"pageSize,omitempty"`
	SSL                     *SSL              `yaml:"ssl,omitempty"`
	CredsPath               *string           `yaml:"credentialsPath,omitempty"`
	Env                     map[string]string `yaml:"env"`

	// derived
	Credentials map[string]any `yaml:"-"`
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

func NewFromFile(fname string) (*Config, error) {
	data, err := os.ReadFile(fname)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %v", fname, err)
	}

	// Unknown keys are errors, so a legacy key such as providerParams or a
	// misspelled key under provider/engine is not silently ignored.
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err = dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) { // io.EOF: empty file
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

	if cfg.Provider.Creds != nil {
		return fmt.Errorf("provider.creds is not supported in the config file; use credentialsPath")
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
