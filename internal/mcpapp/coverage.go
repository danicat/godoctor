package mcpapp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/tools/cover"
)

// ParseCoverageProfile parses a Go coverage.out file using golang.org/x/tools/cover
// and attributes statement blocks to their enclosing Go functions.
// Both covPath (confined to workspaceDir or os.TempDir()) and parsed Go source files
// (confined strictly to workspaceDir) are validated via confinePath.
func ParseCoverageProfile(workspaceDir, covPath string) ([]FnCoverage, error) {
	safeCovPath, err := confinePath(workspaceDir, covPath, false)
	if err != nil {
		// Gateboard and RunTests write ephemeral coverage profiles inside os.TempDir().
		safeCovPath, err = confinePath(os.TempDir(), covPath, false)
		if err != nil {
			return nil, err
		}
	}

	profiles, err := cover.ParseProfiles(safeCovPath)
	if err != nil {
		return nil, err
	}

	modPath := readModulePath(workspaceDir)
	fset := token.NewFileSet()
	var results []FnCoverage

	for _, prof := range profiles {
		relFile := prof.FileName
		if modPath != "" && strings.HasPrefix(relFile, modPath+"/") {
			relFile = strings.TrimPrefix(relFile, modPath+"/")
		}
		absFile, err := confinePath(workspaceDir, filepath.FromSlash(relFile), false)
		if err != nil {
			continue
		}
		astFile, err := parser.ParseFile(fset, absFile, nil, 0)
		if err != nil {
			continue
		}

		pkgDir := filepath.ToSlash(filepath.Dir(relFile))
		if pkgDir == "." {
			pkgDir = "."
		} else {
			pkgDir = "./" + pkgDir
		}

		for _, decl := range astFile.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			sLine := fset.Position(fd.Pos()).Line
			eLine := fset.Position(fd.End()).Line

			stmts, covered := 0, 0
			var uncovered []LineSpan
			for _, b := range prof.Blocks {
				if b.StartLine >= sLine && b.EndLine <= eLine {
					stmts += b.NumStmt
					if b.Count > 0 {
						covered += b.NumStmt
					} else {
						uncovered = append(uncovered, LineSpan{
							StartLine: b.StartLine,
							EndLine:   b.EndLine,
							Stmts:     b.NumStmt,
						})
					}
				}
			}
			if stmts == 0 {
				continue
			}

			fnName := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) > 0 {
				fnName = formatReceiver(fd.Recv.List[0].Type) + "." + fnName
			}

			results = append(results, FnCoverage{
				Package:        pkgDir,
				File:           filepath.ToSlash(relFile),
				Func:           fnName,
				StartLine:      sLine,
				EndLine:        eLine,
				Stmts:          stmts,
				Covered:        covered,
				CoveragePct:    float64(covered) * 100.0 / float64(stmts),
				UncoveredSpans: uncovered,
			})
		}
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].CoveragePct == results[j].CoveragePct {
			return results[i].Stmts > results[j].Stmts
		}
		return results[i].CoveragePct < results[j].CoveragePct
	})
	return results, nil
}

func formatReceiver(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return "*" + formatReceiver(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return formatReceiver(t.X)
	default:
		return "recv"
	}
}

func readModulePath(workspaceDir string) string {
	goModPath, err := confinePath(workspaceDir, "go.mod", false)
	if err != nil {
		return ""
	}
	f, err := os.Open(goModPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

// EnrichCoverageWithSelene overlays surviving mutant counts from .godoctor/testquery.db onto FnCoverage rows.
func EnrichCoverageWithSelene(ctx context.Context, workspaceDir string, cov []FnCoverage) {
	if len(cov) == 0 {
		return
	}
	dbPath, err := confinePath(workspaceDir, filepath.Join(".godoctor", "testquery.db"), false)
	if err != nil {
		return
	}
	if _, err := exec.LookPath("sqlite3"); err != nil {
		return
	}
	out, _, code := runSplit(ctx, workspaceDir, "sqlite3", "-readonly", "-json", dbPath,
		"SELECT file, function_name, COUNT(*) AS cnt FROM selene WHERE status = 'survived' GROUP BY file, function_name;")
	if code != 0 || len(bytes.TrimSpace(out)) == 0 {
		return
	}
	var rows []struct {
		File         string `json:"file"`
		FunctionName string `json:"function_name"`
		Cnt          int    `json:"cnt"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return
	}
	byKey := make(map[string]int, len(rows))
	for _, r := range rows {
		byKey[filepath.ToSlash(r.File)+"|"+r.FunctionName] = r.Cnt
	}
	for i := range cov {
		if c, ok := byKey[cov[i].File+"|"+cov[i].Func]; ok {
			cov[i].MutantsAlive = c
		}
	}
}
