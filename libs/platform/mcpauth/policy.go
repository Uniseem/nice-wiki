// Package mcpauth 定义外部 MCP 客户端可调用的站点操作。
package mcpauth

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
)

const (
	Read          = "read"
	Write         = "write"
	Deployment    = "deployment"
	Connect       = "portal:connectMCP"
	SessionPrefix = "mcp."
)

//go:embed policy.json
var policyJSON []byte

var actions = readPolicy()

func readPolicy() map[string][]string {
	var policy map[string][]string
	if err := json.Unmarshal(policyJSON, &policy); err != nil {
		panic(err)
	}
	return policy
}

func IsSession(id string) bool {
	return strings.HasPrefix(id, SessionPrefix)
}

func Allows(scope, action string) bool {
	return action == Connect || slices.Contains(actions[Read], action) || ((scope == Write || scope == Deployment) && slices.Contains(actions[Write], action))
}
