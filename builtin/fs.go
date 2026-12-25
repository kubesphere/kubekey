//go:build builtin
// +build builtin

/*
Copyright 2023 The KubeSphere Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package builtin

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"
)

// Playbooks are grouped by consumer in the source tree, while the KubeKey
// project layout expects playbooks directly under playbooks/. Only the core
// playbooks are embedded in the CLI/controller binary; CAPKK playbooks are
// shipped in the executor image.
//
//go:embed playbooks/core roles
var projectAssets embed.FS

// projectFS presents the embedded assets as a standard KubeKey project:
// playbooks/<name>.yaml resolves to playbooks/core/<name>.yaml, and roles/
// resolves to the shared roles tree.
type projectFS struct {
	assets embed.FS
}

// BuiltinPlaybook is the embedded KubeKey project used by the builtin project
// provider. It exposes the flat project layout (playbooks/ and roles/).
var BuiltinPlaybook projectFS = projectFS{assets: projectAssets}

func remapPathError(op, name string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return &fs.PathError{Op: op, Path: name, Err: pathErr.Err}
	}
	return err
}

func invalidPath(op, name string) error {
	return &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
}

func projectPath(name string) string {
	if strings.HasPrefix(name, "playbooks/") {
		return path.Join("playbooks/core", strings.TrimPrefix(name, "playbooks/"))
	}
	return name
}

// Open implements fs.FS.
func (f projectFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, invalidPath("open", name)
	}
	switch name {
	case ".":
		return &dirFile{name: ".", entries: f.rootEntries()}, nil
	case "playbooks":
		entries, err := f.assets.ReadDir("playbooks/core")
		if err != nil {
			return nil, remapPathError("open", name, err)
		}
		return &dirFile{name: "playbooks", entries: entries}, nil
	}
	file, err := f.assets.Open(projectPath(name))
	if err != nil {
		return nil, remapPathError("open", name, err)
	}
	return file, nil
}

// ReadFile implements fs.ReadFileFS.
func (f projectFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, invalidPath("read", name)
	}
	data, err := f.assets.ReadFile(projectPath(name))
	if err != nil {
		return nil, remapPathError("read", name, err)
	}
	return data, nil
}

// ReadDir implements fs.ReadDirFS.
func (f projectFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, invalidPath("readdir", name)
	}
	if name == "." {
		return f.rootEntries(), nil
	}
	entries, err := f.assets.ReadDir(projectPath(name))
	if err != nil {
		return nil, remapPathError("readdir", name, err)
	}
	return entries, nil
}

// Stat implements fs.StatFS.
func (f projectFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, invalidPath("stat", name)
	}
	switch name {
	case ".", "playbooks":
		return dirInfo{name: name}, nil
	}
	info, err := fs.Stat(f.assets, projectPath(name))
	if err != nil {
		return nil, remapPathError("stat", name, err)
	}
	return info, nil
}

func (f projectFS) rootEntries() []fs.DirEntry {
	return []fs.DirEntry{
		dirEntry{info: dirInfo{name: "playbooks"}},
		dirEntry{info: dirInfo{name: "roles"}},
	}
}

type dirInfo struct {
	name string
}

func (d dirInfo) Name() string       { return d.name }
func (d dirInfo) Size() int64        { return 0 }
func (d dirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (d dirInfo) ModTime() time.Time { return time.Time{} }
func (d dirInfo) IsDir() bool        { return true }
func (d dirInfo) Sys() any           { return nil }

type dirEntry struct {
	info dirInfo
}

func (d dirEntry) Name() string               { return d.info.name }
func (d dirEntry) IsDir() bool                { return true }
func (d dirEntry) Type() fs.FileMode          { return fs.ModeDir }
func (d dirEntry) Info() (fs.FileInfo, error) { return d.info, nil }

type dirFile struct {
	name    string
	entries []fs.DirEntry
	offset  int
}

func (d *dirFile) Stat() (fs.FileInfo, error) { return dirInfo{name: path.Base(d.name)}, nil }
func (d *dirFile) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: fs.ErrInvalid}
}
func (d *dirFile) Close() error { return nil }
func (d *dirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	remaining := d.entries[d.offset:]
	if n <= 0 {
		d.offset = len(d.entries)
		return remaining, nil
	}
	if len(remaining) == 0 {
		return nil, io.EOF
	}
	if len(remaining) > n {
		remaining = remaining[:n]
	}
	d.offset += len(remaining)
	return remaining, nil
}
