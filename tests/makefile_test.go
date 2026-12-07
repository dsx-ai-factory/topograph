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

// inherited lists the variables the Makefile reads, and those an outer make
// passes down, that runMake drops from the test's environment. Under make test,
// the outer make exports GIT_REF and IMAGE_TAG and puts its command-line
// variables in MAKEFLAGS, which would override the values a case sets.
var inherited = map[string]bool{
	"GIT_REF": true, "IMAGE_TAG": true, "IMAGE_REPO": true,
	"MAKEFLAGS": true, "MFLAGS": true, "MAKELEVEL": true,
}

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
	// make reads the Makefile in a child process, which the go test cache does
	// not track; stat it here so that changing it reruns the test.
	_, err := os.Stat(filepath.Join("..", "Makefile"))
	require.NoError(t, err)

	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o755))
	shim := filepath.Join(bin, "go")
	require.NoError(t, os.WriteFile(shim, []byte(recorder), 0o755))
	record := filepath.Join(dir, "record")

	cmd := exec.Command("make", append([]string{"-s", "TARGETS=topograph", "DOCKER_BIN=" + shim}, args...)...)
	cmd.Dir = ".."
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !inherited[name] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RECORD="+record)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	data, err := os.ReadFile(record)
	require.NoError(t, err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// gitBranch creates a repository with one empty commit on branch and returns
// the environment that points git at it, so the Makefile finds branch as the
// ref instead of reading GIT_REF.
func gitBranch(t *testing.T, branch string) []string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}

	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", branch},
		{"-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "--no-verify", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	return []string{"GIT_DIR=" + filepath.Join(dir, ".git"), "GIT_WORK_TREE=" + dir}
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
		name   string
		branch bool // check out ref as a branch instead of setting GIT_REF
		env    []string
		args   []string
	}{
		{name: "build, environment", env: []string{"GIT_REF=" + ref}, args: []string{"build"}},
		{name: "build, command line", args: []string{"build", "GIT_REF=" + ref}},
		{name: "build, discovered branch", branch: true, args: []string{"build"}},
		{name: "build-%, environment", env: []string{"GIT_REF=" + ref}, args: []string{"build-linux-amd64"}},
		{name: "build-%, command line", args: []string{"build-linux-amd64", "GIT_REF=" + ref}},
		{name: "build-%, discovered branch", branch: true, args: []string{"build-linux-amd64"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			if tc.branch {
				env = gitBranch(t, ref)
			}
			flags := ldflags(t, runMake(t, env, tc.args...))
			require.Truef(t, strings.HasSuffix(flags, version), "%s", flags)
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
