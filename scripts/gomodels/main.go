// gomodels 在 make gen 中裁剪服务内部未引用的 OpenAPI 类型。
// 运行时请求校验始终使用完整的内嵌规格，不依赖 Go 类型的覆盖范围。
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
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
	file, err := parser.ParseFile(set, name, nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	if err := writeSpec(filepath.Dir(name), file); err != nil {
		return err
	}
	// 隐式使用的 JSON 编解码等方法跟随类型保留。
	decls := map[string][]ast.Decl{}
	for _, decl := range file.Decls {
		add := func(key string) { decls[key] = append(decls[key], decl) }
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "GetSwagger" {
				continue
			}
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
						if id.Name == "swaggerSpec" {
							continue
						}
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
		if key == "GetSwagger" || used[key] {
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
	used["apivalidate"] = true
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
	// 外部引用已在打包时展开。嵌入规范本身，避免每个服务都编入解压、缓存和路径解析代码。
	file.Decls[0].(*ast.GenDecl).Specs = append(file.Decls[0].(*ast.GenDecl).Specs, &ast.ImportSpec{
		Name: ast.NewIdent("_"), Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote("embed")},
	})
	imports := file.Decls[0].(*ast.GenDecl)
	shared := map[string]string{
		"PublishedRevisionRef": "contentHash,dataEpoch,documentId,publishedRevisionId,revision,schemaVersion",
		"ObjectRef":            "byteSize,mediaType,objectId,owner,sha256,version",
		"AssetVersionRef":      "assetId,byteSize,mediaType,sha256,version",
		"EmbeddingSpace":       "dimensions,modelVersion,preprocessingVersion,provider,spaceId",
		"MemoryContext":        "byteSize,language,mappingRevision,taskId,text,versionHash",
		"PageInfo":             "hasMore,nextCursor",
		"AcceptedJob":          "jobId,operationId,state",
	}
	replaced := map[string]string{}
	removed := map[ast.Node]bool{}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.TYPE {
			continue
		}
		for _, spec := range group.Specs {
			typ := spec.(*ast.TypeSpec)
			object, ok := typ.Type.(*ast.StructType)
			if !ok {
				continue
			}
			var names []string
			for _, field := range object.Fields.List {
				if field.Tag == nil {
					continue
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					return err
				}
				names = append(names, strings.Split(reflect.StructTag(tag).Get("json"), ",")[0])
			}
			for name, fields := range shared {
				if (typ.Name.Name == name || typ.Name.Name == "CommonSchema"+name) && strings.Join(names, ",") == fields {
					replaced[typ.Name.Name] = name
					removed[typ] = true
					break
				}
			}
		}
		group.Specs = slices.DeleteFunc(group.Specs, func(s ast.Spec) bool { return removed[s.(*ast.TypeSpec)] })
		if len(group.Specs) == 0 {
			removed[decl] = true
		}
	}
	names := make([]string, 0, len(replaced))
	for name := range replaced {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		file.Decls = append(file.Decls, &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{
			Name: ast.NewIdent(name), Assign: token.NoPos,
			Type: &ast.SelectorExpr{X: ast.NewIdent("schema"), Sel: ast.NewIdent(replaced[name])},
		}}})
	}
	file.Decls = slices.DeleteFunc(file.Decls, func(d ast.Decl) bool { return removed[d] })
	usedImports := map[string]bool{"apivalidate": true}
	for node := range ast.Preorder(file) {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if id, ok := selector.X.(*ast.Ident); ok {
				usedImports[id.Name] = true
			}
		}
	}
	var kept []ast.Spec
	for _, spec := range imports.Specs {
		item := spec.(*ast.ImportSpec)
		if item.Path.Value == strconv.Quote("embed") {
			kept = append(kept, item)
			continue
		}
		if usedImports[importName(item)] {
			kept = append(kept, item)
			continue
		}
	}
	imports.Specs = kept
	if usedImports["schema"] && !slices.ContainsFunc(imports.Specs, func(s ast.Spec) bool {
		return importName(s.(*ast.ImportSpec)) == "schema"
	}) {
		imports.Specs = append(imports.Specs, &ast.ImportSpec{Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote("nice-wiki/libs/platform/schema")}})
	}
	var buf bytes.Buffer
	buf.WriteString("// Code generated by make gen from contracts; DO NOT EDIT.\n")
	if err := format.Node(&buf, token.NewFileSet(), file); err != nil {
		return err
	}
	buf.WriteString(`
//go:embed openapi.gen.json
var specification []byte

// GetSwagger 返回独立的可修改实例，避免不同路由组相互影响。
func GetSwagger() (*openapi3.T, error) {
	return apivalidate.LoadSpec(specification)
}
`)
	data := []byte(strings.Replace(string(buf.Bytes()), "func GetSwagger() (*openapi3.T, error)", "func GetSwagger() (*apivalidate.T, error)", 1))
	src, err := format.Source(data)
	if err != nil {
		return err
	}
	return os.WriteFile(name, src, 0644)
}

// writeSpec 保持 oapi-codegen 规范化后的 JSON 原字节，含 operationId 和所有校验条件。
func writeSpec(dir string, file *ast.File) error {
	for node := range ast.Preorder(file) {
		v, ok := node.(*ast.ValueSpec)
		if !ok || len(v.Names) != 1 || v.Names[0].Name != "swaggerSpec" {
			continue
		}
		var encoded strings.Builder
		for _, item := range v.Values[0].(*ast.CompositeLit).Elts {
			part, err := strconv.Unquote(item.(*ast.BasicLit).Value)
			if err != nil {
				return err
			}
			encoded.WriteString(part)
		}
		z, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded.String())))
		if err != nil {
			return err
		}
		defer z.Close()
		data, err := io.ReadAll(z)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "openapi.gen.json"), data, 0644)
	}
	return fmt.Errorf("oapi-codegen 未输出内嵌规格")
}
