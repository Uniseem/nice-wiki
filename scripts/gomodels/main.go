// gomodels 在 make gen 中裁剪服务内部未引用的 OpenAPI 类型。
// 运行时请求校验始终使用完整的内嵌规格，不依赖 Go 类型的覆盖范围。
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func main() {
	for _, root := range os.Args[1:] {
		if err := prune(root); err != nil {
			log.Fatalf("%s 生成接口类型失败：%v", root, err)
		}
	}
}

func importName(spec *ast.ImportSpec) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	name, _ := strconv.Unquote(spec.Path.Value)
	return path.Base(name)
}

// 扫描所有构建目标与已有测试，显式重命名的导入也按实际名称解析。
func references(root string, mark func(string)) error {
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "web", "node_modules", "vendor", "gen":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for node := range ast.Preorder(file) {
			if id, ok := node.(*ast.Ident); ok && conversion(id.Name) {
				mark(id.Name)
			}
		}
		for _, spec := range file.Imports {
			if !strings.HasSuffix(spec.Path.Value, `/internal/gen"`) {
				continue
			}
			alias := importName(spec)
			if alias == "." {
				return fmt.Errorf("%s 请显式引用 gen 包", name)
			}
			for node := range ast.Preorder(file) {
				if sel, ok := node.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
						mark(sel.Sel.Name)
					}
				}
			}
		}
		return nil
	})
}

// 联合类型的显式转换只保留源码或接口声明引用的分支。
func conversion(name string) bool {
	switch name {
	case "Discriminator", "ValueByDiscriminator":
		return true
	}
	for _, prefix := range []string{"As", "From", "Merge"} {
		if suffix, ok := strings.CutPrefix(name, prefix); ok && ast.IsExported(suffix) {
			return true
		}
	}
	return false
}

func prune(root string) error {
	name := filepath.Join(root, "internal/gen/openapi.gen.go")
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, name, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	comments := ast.NewCommentMap(set, file, file.Comments)
	// 隐式使用的 JSON 编解码等方法跟随类型保留。
	decls := map[string][]ast.Decl{}
	for _, decl := range file.Decls {
		add := func(key string) { decls[key] = append(decls[key], decl) }
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil || conversion(d.Name.Name) {
				add(d.Name.Name)
			} else {
				for node := range ast.Preorder(d.Recv.List[0].Type) {
					if id, ok := node.(*ast.Ident); ok {
						add(id.Name)
					}
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					add(s.Name.Name)
				case *ast.ValueSpec:
					for _, id := range s.Names {
						add(id.Name)
					}
				}
			}
		}
	}
	keep := map[ast.Decl]bool{}
	used := map[string]bool{}
	var mark func(string)
	mark = func(key string) {
		if used[key] {
			return
		}
		used[key] = true
		for _, d := range decls[key] {
			if !keep[d] {
				keep[d] = true
				for node := range ast.Preorder(d) {
					if id, ok := node.(*ast.Ident); ok {
						mark(id.Name)
					}
				}
			}
		}
	}
	mark("GetSwagger")
	if err := references(root, mark); err != nil {
		return err
	}
	file.Decls = slices.DeleteFunc(file.Decls, func(d ast.Decl) bool {
		if group, ok := d.(*ast.GenDecl); ok && group.Tok == token.IMPORT {
			group.Specs = slices.DeleteFunc(group.Specs, func(s ast.Spec) bool {
				return !used[importName(s.(*ast.ImportSpec))]
			})
			return false
		}
		return !keep[d]
	})
	file.Comments = comments.Filter(file).Comments()
	var buf bytes.Buffer
	if err := format.Node(&buf, set, file); err != nil {
		return err
	}
	return os.WriteFile(name, buf.Bytes(), 0644)
}
