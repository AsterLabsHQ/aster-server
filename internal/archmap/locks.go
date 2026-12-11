package archmap

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var explicitLock = regexp.MustCompile(`(?i)\b(?:FOR\s+(?:NO\s+KEY\s+UPDATE|KEY\s+SHARE|UPDATE|SHARE)|LOCK\s+TABLE|pg_(?:try_)?advisory_(?:xact_)?lock(?:_shared)?)\b`)

type lockSite struct {
	path, symbol, clause string
	line                 int
}

type cursorSite struct {
	path, symbol string
	line         int
}

// WriteLockInventory locates explicit SQL lock clauses in the current Go source
// and migrations. The narrative map interprets transaction order, implicit
// write locks, foreign-key locks and cursor semantics across these call sites.
func WriteLockInventory(sourceRoot string, output io.Writer) error {
	var sites []lockSite
	var cursors []cursorSite
	for _, directory := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(sourceRoot, directory), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				switch path {
				case filepath.Join(sourceRoot, "internal", "archmap"), filepath.Join(sourceRoot, "internal", "archguard"):
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			goSites, codecs, err := inspectGoLocks(sourceRoot, path)
			if err != nil {
				return err
			}
			sites = append(sites, goSites...)
			cursors = append(cursors, codecs...)
			return nil
		})
		if err != nil {
			return err
		}
	}
	migrationDir := filepath.Dir(filepath.FromSlash(ActiveBaselineSQL))
	files, err := os.ReadDir(filepath.Join(sourceRoot, migrationDir))
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".sql" {
			continue
		}
		path := filepath.Join(migrationDir, file.Name())
		ddl, err := os.ReadFile(filepath.Join(sourceRoot, path))
		if err != nil {
			return err
		}
		sites = append(sites, scanLockClauses(string(ddl), filepath.ToSlash(path), "数据库迁移", 1)...)
	}

	var report strings.Builder
	fmt.Fprintf(&report, "# SQL 显式锁位点索引\n\n当前源码和迁移共找到 %d 处显式行锁、表锁和 advisory lock。索引由 `cmd/archmap` 生成。事务边界和锁序解释见 [锁序与游标地图](lock-and-cursor-map.md)。\n\n", len(sites))
	report.WriteString("| 源码 | 函数或常量 | 锁语句片段 |\n|---|---|---|\n")
	for _, site := range sites {
		clause := strings.NewReplacer("|", `\|`, "`", "&#96;").Replace(site.clause)
		fmt.Fprintf(&report, "| [%s:%d](../../%s#L%d) | `%s` | `%s` |\n", site.path, site.line, site.path, site.line, site.symbol, clause)
	}
	fmt.Fprintf(&report, "\n## 命名的游标编解码入口\n\n当前 Go 源码共找到 %d 个 `encode` / `decode` 命名入口。直接内联编码的游标及无编解码器的工作水位见锁序地图。\n\n| 源码 | 函数 |\n|---|---|\n", len(cursors))
	for _, cursor := range cursors {
		fmt.Fprintf(&report, "| [%s:%d](../../%s#L%d) | `%s` |\n", cursor.path, cursor.line, cursor.path, cursor.line, cursor.symbol)
	}
	_, err = io.WriteString(output, report.String())
	return err
}

func inspectGoLocks(root, path string) ([]lockSite, []cursorSite, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return nil, nil, err
	}
	relative = filepath.ToSlash(relative)
	var sites []lockSite
	var cursors []cursorSite
	collect := func(node ast.Node, name string) {
		ast.Inspect(node, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			// Keep the Go source's newlines so links for raw SQL point to the
			// actual clause. Interpreted strings occupy one Go source line.
			body := literal.Value[1 : len(literal.Value)-1]
			line := files.Position(literal.Pos()).Line
			if literal.Value[0] == '"' {
				body, _ = strconv.Unquote(literal.Value)
				body = strings.Join(strings.Fields(body), " ")
			}
			sites = append(sites, scanLockClauses(body, relative, name, line)...)
			return false
		})
	}
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			name := declaration.Name.Name
			collect(declaration, name)
			if (strings.HasPrefix(name, "encode") || strings.HasPrefix(name, "decode")) &&
				(strings.Contains(name, "Cursor") || strings.HasSuffix(name, "Position")) {
				cursors = append(cursors, cursorSite{relative, name, files.Position(declaration.Pos()).Line})
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok {
					collect(value, value.Names[0].Name)
				}
			}
		}
	}
	return sites, cursors, nil
}

func scanLockClauses(source, path, symbol string, line int) []lockSite {
	matches := explicitLock.FindAllStringIndex(source, -1)
	sites := make([]lockSite, 0, len(matches))
	for _, match := range matches {
		start, end := match[0], match[1]
		if nextLine := strings.IndexByte(source[end:], '\n'); nextLine >= 0 {
			end += nextLine
		} else {
			end = len(source)
		}
		sites = append(sites, lockSite{
			path: path, symbol: symbol, clause: strings.Join(strings.Fields(source[start:end]), " "),
			line: line + strings.Count(source[:start], "\n"),
		})
	}
	return sites
}
