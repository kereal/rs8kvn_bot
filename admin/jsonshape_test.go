package admin

// Guard against key divergence: every json tag in the DTOs of package admin
// must be present in the panel code (admin/src/**). The test catches the most
// common class of regressions — a DTO field was renamed and the view was
// forgotten: the screen silently shows an empty cell, because JSON.parse does
// not fail on a missing key.
//
// Comparison is by text, not by the Svelte AST: the panel reads keys both in
// templates ({row.sent_count}) and in scripts (item.total), and the bundler
// does not rename them.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// collectJSONTags returns the set of json names from the structs of package
// admin.
func collectJSONTags(t *testing.T) map[string]string {
	t.Helper()

	tags := make(map[string]string)

	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		require.NoError(t, err)

		ast.Inspect(file, func(node ast.Node) bool {
			structType, ok := node.(*ast.StructType)
			if !ok {
				return true
			}

			for _, field := range structType.Fields.List {
				if field.Tag == nil {
					continue
				}

				raw, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					continue
				}

				tag, ok := reflectTagValue(raw, "json")
				if !ok || tag == "-" {
					continue
				}

				tag = strings.Split(tag, ",")[0]
				if tag == "" {
					continue
				}

				tags[tag] = name
			}

			return false
		})
	}

	return tags
}

func reflectTagValue(structTag, key string) (string, bool) {
	for _, part := range strings.Split(structTag, " ") {
		value, ok := strings.CutPrefix(part, key+":")
		if !ok {
			continue
		}

		unquoted, err := strconv.Unquote(value)
		if err != nil {
			return "", false
		}

		return unquoted, true
	}

	return "", false
}

// panelSource glues the whole panel frontend into one line: a key counts as
// read if it occurs anywhere in admin/src.
func panelSource(t *testing.T) string {
	t.Helper()

	var builder strings.Builder

	src := os.DirFS("src")

	err := fs.WalkDir(src, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() {
			return nil
		}

		switch {
		case strings.HasSuffix(path, ".svelte"),
			strings.HasSuffix(path, ".js"),
			strings.HasSuffix(path, ".ts"),
			strings.HasSuffix(path, ".css"):
		default:
			return nil
		}

		data, err := fs.ReadFile(src, path)
		if err != nil {
			return err
		}

		builder.Write(data)
		builder.WriteString("\n")

		return nil
	})
	require.NoError(t, err)

	require.NotEmpty(t, builder.String(), "admin/src is empty — the guard would be vacuously green")

	return builder.String()
}

// TestPanelReadsEveryJSONKey — a json tag without a mention in admin/src
// means either a dead field in the DTO or a forgotten view.
func TestPanelReadsEveryJSONKey(t *testing.T) {
	t.Parallel()

	tags := collectJSONTags(t)
	require.NotEmpty(t, tags, "no json tags found — parser broke")

	source := panelSource(t)

	t.Logf("guarded json keys: %d", len(tags))

	var missing []string

	for tag, file := range tags {
		if !strings.Contains(source, tag) {
			missing = append(missing, tag+" ("+file+")")
		}
	}

	sort.Strings(missing)

	assert.Empty(t, missing,
		"json-ключи не встречаются в admin/src: переименуйте вью или уберите поле из DTO")
}
