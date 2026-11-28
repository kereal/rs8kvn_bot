package admin

// Guard от расхождения ключей: каждый json-тег в DTO пакета admin должен
// встречаться в коде панели (admin/src/**). Тест ловит самый частый класс
// регрессий — переименовали поле DTO и забыли вью: экран молча показывает
// пустую ячейку, потому что JSON.parse не падает на отсутствующем ключе.
//
// Сравнение по тексту, а не по AST Svelte: панель читает ключи и в шаблонах
// ({row.sent_count}), и в скриптах (item.total), а бандлер их не переименовывает.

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

// collectJSONTags возвращает множество json-имён из структур пакета admin.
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

// panelSource склеивает весь фронтенд панели в одну строку: ключ считается
// прочитанным, если он встречается где угодно в admin/src.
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

// TestPanelReadsEveryJSONKey — json-тег без упоминания в admin/src означает
// либо мёртвое поле в DTO, либо забытую вью.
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
