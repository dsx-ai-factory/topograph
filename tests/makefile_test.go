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

package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// recorder is a shell script that appends its arguments, one per line, to
// $RECORD. It stands in for go and docker so the Makefile recipes can run
// without building anything.
const recorder = "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> \"$RECORD\"; done\n"

// runMake runs make in the repository root with go and DOCKER_BIN replaced by
// the recorder, and returns the recorded arguments.
func runMake(t *testing.T, env []string, args ...string) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not found")
	}

	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	shim := filepath.Join(bin, "go")
	require.NoError(t, os.WriteFile(shim, []byte(recorder), 0o755))
	record := filepath.Join(dir, "record")

	cmd := exec.Command("make", append([]string{"-s", "TARGETS=topograph", "DOCKER_BIN=" + shim}, args...)...)
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RECORD="+record)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	data, err := os.ReadFile(record)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func ldflags(t *testing.T, recorded []string) string {
	t.Helper()
	for i, a := range recorded {
		if a == "-ldflags" && i+1 < len(recorded) {
			return recorded[i+1]
		}
	}
	t.Fatalf("no -ldflags in %q", recorded)
	return ""
}

// A ref with make or shell syntax must reach the recipes verbatim, including
// through the recursive make started by build-% and image-push.
func TestMakefileKeepsRefLiteral(t *testing.T) {
	const ref = "x$(id)x"
	const version = "internal/version.Version=" + ref

	for _, tc := range []struct {
		name string
		env  []string
		args []string
	}{
		{name: "build, environment", env: []string{"GIT_REF=" + ref}, args: []string{"build"}},
		{name: "build, command line", args: []string{"build", "GIT_REF=" + ref}},
		{name: "build-%, environment", env: []string{"GIT_REF=" + ref}, args: []string{"build-linux-amd64"}},
		{name: "build-%, command line", args: []string{"build-linux-amd64", "GIT_REF=" + ref}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, strings.HasSuffix(ldflags(t, runMake(t, tc.env, tc.args...)), version))
		})
	}

	t.Run("build-%, unterminated reference", func(t *testing.T) {
		const odd = "feature/$("
		flags := ldflags(t, runMake(t, []string{"GIT_REF=" + odd}, "build-linux-amd64"))
		require.True(t, strings.HasSuffix(flags, "internal/version.Version="+odd), flags)
	})

	t.Run("image-push, default tag", func(t *testing.T) {
		recorded := runMake(t, []string{"GIT_REF=" + ref}, "image-push", "IMAGE_REPO=example.com/topograph")
		require.Contains(t, recorded, "GIT_REF="+ref)
		require.Contains(t, recorded, "example.com/topograph:"+ref)
		for _, a := range recorded {
			if strings.HasPrefix(a, "example.com/topograph:") {
				require.Equal(t, "example.com/topograph:"+ref, a)
			}
		}
	})

	t.Run("image-push, explicit tag", func(t *testing.T) {
		recorded := runMake(t, nil, "image-push", "IMAGE_TAG="+ref)
		require.Contains(t, recorded, "ghcr.io/dsx-ai-factory/topograph:"+ref)
		for _, a := range recorded {
			if strings.HasPrefix(a, "ghcr.io/dsx-ai-factory/topograph:") {
				require.Equal(t, "ghcr.io/dsx-ai-factory/topograph:"+ref, a)
			}
		}
	})
}
