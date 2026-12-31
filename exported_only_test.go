// Copyright (c) Peter Newcomb. All rights reserved.
// Licensed under the MIT License.

package streampool_test

import (
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// Some parts of the package are applications of its exported API, which others could have
// written: their files use no unexported name that another file declares.
func TestExportedAPIOnly(t *testing.T) {
	parts := []struct {
		files  []string
		except []string // unexported names that they may use
	}{
		{
			files: []string{"resequencer.go", "resequencer_position.go"},
			// Fields of Option. A package of its own would have an option type of its own.
			except: []string{"maxDelay", "maxPending"},
		},
	}

	pkg, err := build.ImportDir(".", 0)
	require.NoError(t, err)
	fset := token.NewFileSet()
	files := make([]*ast.File, len(pkg.GoFiles))
	for i, name := range pkg.GoFiles {
		files[i], err = parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	checked, err := conf.Check(pkg.ImportPath, fset, files, info)
	require.NoError(t, err)

	fileOf := func(pos token.Pos) string { return filepath.Base(fset.Position(pos).Filename) }
	for _, part := range parts {
		for _, name := range part.files {
			require.Contains(t, pkg.GoFiles, name)
		}
		used := map[string]bool{}
		for id, obj := range info.Uses {
			if obj.Pkg() != checked || obj.Exported() ||
				!slices.Contains(part.files, fileOf(id.Pos())) || slices.Contains(part.files, fileOf(obj.Pos())) {
				continue
			}
			used[obj.Name()] = true
			if !slices.Contains(part.except, obj.Name()) {
				t.Errorf("%s uses %s, which is not exported", fset.Position(id.Pos()), obj.Name())
			}
		}
		for _, name := range part.except {
			require.True(t, used[name], "%s is no longer an exception", name)
		}
	}
}
