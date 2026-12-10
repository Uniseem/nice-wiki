package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/mcpauth"
	portal "nice-wiki/modules/portal/internal"
)

const maxDeploymentFile = 1 << 20

type deploymentFiles struct {
	directory string
	names     []string
	mu        sync.Mutex
}

type deploymentFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	SHA256  string `json:"sha256"`
}

type readDeploymentInput struct {
	Name string `json:"name" jsonschema:"清单中的文件名"`
}

type writeDeploymentInput struct {
	Name           string `json:"name" jsonschema:"清单中的文件名"`
	ExpectedSHA256 string `json:"expectedSha256" jsonschema:"最近读取的文件 SHA-256"`
	Content        string `json:"content" jsonschema:"文件的新完整文本"`
}

func (a *Application) addMCPDeploymentTools(server *mcp.Server) {
	files := &deploymentFiles{directory: a.config.MCPDeploymentRoot, names: a.config.MCPDeploymentFiles}
	mcp.AddTool(server, &mcp.Tool{Name: "deployment_list_files", Description: "列出部署清单里可由 AI 管理的文件。", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string][]string, error) {
			if err := requireDeploymentScope(ctx); err != nil {
				return nil, nil, err
			}
			return nil, map[string][]string{"files": files.names}, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "deployment_read_file", Description: "读取部署清单中的文件文本与当前 SHA-256。", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *mcp.CallToolRequest, input readDeploymentInput) (*mcp.CallToolResult, deploymentFile, error) {
			if err := requireDeploymentScope(ctx); err != nil {
				return nil, deploymentFile{}, err
			}
			result, err := files.read(input.Name)
			return nil, result, err
		})
	mcp.AddTool(server, &mcp.Tool{Name: "deployment_write_file", Description: "用读取时的 SHA-256 更新指定部署文件。"},
		func(ctx context.Context, _ *mcp.CallToolRequest, input writeDeploymentInput) (*mcp.CallToolResult, deploymentFile, error) {
			if err := requireDeploymentScope(ctx); err != nil {
				return nil, deploymentFile{}, err
			}
			result, err := files.write(ctx, input)
			return nil, result, err
		})
}

func requireDeploymentScope(ctx context.Context) error {
	principal, _ := ctx.Value(mcpPrincipalContextKey{}).(portal.MCPPrincipal)
	if principal.Scope != mcpauth.Deployment {
		return errors.New("此令牌没有部署文件权限")
	}
	return nil
}

func (f *deploymentFiles) open(name string) (*os.Root, error) {
	if !slices.Contains(f.names, name) {
		return nil, errors.New("部署文件未登记")
	}
	root, err := os.OpenRoot(f.directory)
	if err != nil {
		return nil, errors.New("部署文件目录不可读")
	}
	return root, nil
}

func (f *deploymentFiles) read(name string) (deploymentFile, error) {
	root, err := f.open(name)
	if err != nil {
		return deploymentFile{}, err
	}
	defer root.Close()
	entry, _, err := readDeploymentFile(root, name)
	return entry, err
}

func readDeploymentFile(root *os.Root, name string) (deploymentFile, os.FileMode, error) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return deploymentFile{}, 0, errors.New("部署文件不可读")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return deploymentFile{}, 0, errors.New("部署文件需要是独立的普通文件")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxDeploymentFile+1))
	if err != nil || len(raw) > maxDeploymentFile {
		return deploymentFile{}, 0, errors.New("部署文件读取失败或超过 1 MiB")
	}
	if !utf8.Valid(raw) {
		return deploymentFile{}, 0, errors.New("部署文件需要是 UTF-8 文本")
	}
	return deploymentFile{Name: name, Content: string(raw), SHA256: platform.HashBytes(raw)}, info.Mode().Perm(), nil
}

func (f *deploymentFiles) write(ctx context.Context, input writeDeploymentInput) (deploymentFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	root, err := f.open(input.Name)
	if err != nil {
		return deploymentFile{}, err
	}
	defer root.Close()
	current, mode, err := readDeploymentFile(root, input.Name)
	if err != nil {
		return deploymentFile{}, err
	}
	if current.SHA256 != input.ExpectedSHA256 {
		return deploymentFile{}, errors.New("文件版本已变化，请重新读取")
	}
	raw := []byte(input.Content)
	if len(raw) > maxDeploymentFile || (filepath.Ext(input.Name) == ".json" && !json.Valid(raw)) {
		return deploymentFile{}, errors.New("部署文件超过 1 MiB 或 JSON 格式不合法")
	}
	temporary := ".mcp-" + platform.NewIdentifier()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return deploymentFile{}, errors.New("部署文件暂时无法写入")
	}
	defer root.Remove(temporary)
	defer file.Close()
	if _, err = file.Write(raw); err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return deploymentFile{}, errors.New("部署文件暂时无法写入")
	}
	if err := ctx.Err(); err != nil {
		return deploymentFile{}, err
	}
	latest, _, err := readDeploymentFile(root, input.Name)
	if err != nil || latest.SHA256 != current.SHA256 {
		return deploymentFile{}, errors.New("文件版本已变化，请重新读取")
	}
	if err := root.Rename(temporary, input.Name); err != nil {
		return deploymentFile{}, errors.New("部署文件暂时无法写入")
	}
	return deploymentFile{Name: input.Name, Content: input.Content, SHA256: platform.HashBytes(raw)}, nil
}
