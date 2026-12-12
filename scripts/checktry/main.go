// checktry 检查每次错误传播都有本函数自己的返回边界，包括匿名函数。
package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	log.SetFlags(0)
	for _, root := range os.Args[1:] {
		if err := filepath.WalkDir(root, inspect); err != nil {
			log.Fatal(err)
		}
	}
}

func inspect(path string, entry fs.DirEntry, err error) error {
	if err != nil {
		return err
	}
	if entry.IsDir() && (entry.Name() == "node_modules" || entry.Name() == "vendor" || strings.HasPrefix(entry.Name(), ".")) {
		return fs.SkipDir
	}
	if !strings.HasSuffix(path, ".go") {
		return nil
	}
	src, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(src, []byte("nice-wiki/libs/platform/try")) {
		return err
	}
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, imp := range file.Imports {
		if strings.Trim(imp.Path.Value, "\"`") == "nice-wiki/libs/platform/try" && imp.Name != nil {
			log.Fatalf("%s 不允许重命名 try 包", set.Position(imp.Pos()))
		}
	}
	text := func(n ast.Node) string {
		return string(src[set.PositionFor(n.Pos(), false).Offset:set.PositionFor(n.End(), false).Offset])
	}
	ast.PreorderStack(file, nil, func(n ast.Node, stack []ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || text(sel.X) != "try" {
			return true
		}
		fail := func() {
			log.Fatalf("%s 必须在本函数开头 defer try.Return(&caught)，只允许直接调用 try 包函数", set.Position(n.Pos()))
		}
		call, ok := stack[len(stack)-1].(*ast.CallExpr)
		if !ok || call.Fun != n {
			fail()
		}
		for _, parent := range slices.Backward(stack) {
			var body *ast.BlockStmt
			var results *ast.FieldList
			switch p := parent.(type) {
			case *ast.GoStmt:
				if p.Call == call {
					fail()
				}
			case *ast.FuncDecl:
				body, results = p.Body, p.Type.Results
			case *ast.FuncLit:
				body, results = p.Body, p.Type.Results
			default:
				continue
			}
			if body == nil {
				continue
			}
			if results == nil || text(results.List[len(results.List)-1]) != "caught error" || text(body.List[0]) != "defer try.Return(&caught)" {
				fail()
			}
			for _, field := range results.List[:len(results.List)-1] {
				// 单个具名结果允许保留调用方需要的部分状态。
				if len(results.List) == 2 && len(field.Names) == 1 && field.Names[0].Name == "result" {
					continue
				}
				if len(field.Names) != 1 || field.Names[0].Name != "_" {
					fail()
				}
			}
			if sel.Sel.Name == "Return" && call != body.List[0].(*ast.DeferStmt).Call {
				fail()
			}
			return true
		}
		fail()
		return false
	})
	return nil
}
