package brains

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"softrains-servo-rpc/internal/rag"
	"strings"
	"time"

	"github.com/ollama/ollama/api"
	"github.com/sirupsen/logrus"
)

// ToolParameter defines a single input argument for a JSON-configured tool.
type ToolParameter struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Required    bool     `json:"required"`
	Enum        []string `json:"enum,omitempty"`
}

// ToolDefinition defines a single tool/skill loaded dynamically from tools.json.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Type        string          `json:"type"` // "rag" or "http_get"
	URL         string          `json:"url,omitempty"`
	TokenEnv    string          `json:"tokenEnv,omitempty"`
	TimeoutMs   int             `json:"timeoutMs,omitempty"`
	Parameters  []ToolParameter `json:"parameters,omitempty"`
}

// ToolRegistryFile represents the top-level JSON structure of tools.json.
type ToolRegistryFile struct {
	SystemPrompt string           `json:"systemPrompt,omitempty"`
	Tools        []ToolDefinition `json:"tools"`
}

// ToolManager handles the dynamic loading, schema generation, and execution lifecycle of all LLM tools.
type ToolManager struct {
	toolsFile string
	logger    *logrus.Logger
	ragEngine *rag.Engine
}

func NewToolManager(toolsFile string, logger *logrus.Logger, ragEngine *rag.Engine) *ToolManager {
	if strings.TrimSpace(toolsFile) == "" {
		toolsFile = "tools.json"
	}
	return &ToolManager{
		toolsFile: toolsFile,
		logger:    logger,
		ragEngine: ragEngine,
	}
}

// LoadTools reads the tool definitions from disk on each invocation so changes are applied in real time.
func (tm *ToolManager) LoadTools() ([]ToolDefinition, string, error) {
	data, err := os.ReadFile(tm.toolsFile)
	if err != nil {
		return nil, "", fmt.Errorf("read tools file %s: %w", tm.toolsFile, err)
	}

	// Support either a top-level {"tools": [...]} object or a raw [...] array of ToolDefinitions.
	var reg ToolRegistryFile
	if err := json.Unmarshal(data, &reg); err == nil && (len(reg.Tools) > 0 || reg.SystemPrompt != "") {
		return reg.Tools, reg.SystemPrompt, nil
	}

	var list []ToolDefinition
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, "", fmt.Errorf("parse tools file %s: %w", tm.toolsFile, err)
	}
	return list, "", nil
}

// BuildOllamaTools converts JSON tool definitions into Ollama API Tool schemas.
func (tm *ToolManager) BuildOllamaTools(defs []ToolDefinition) []api.Tool {
	tools := make([]api.Tool, 0, len(defs))
	for _, def := range defs {
		name := strings.TrimSpace(def.Name)
		if name == "" {
			continue
		}

		props := api.ToolPropertiesMap{}
		var required []string

		for _, param := range def.Parameters {
			pName := strings.TrimSpace(param.Name)
			if pName == "" {
				continue
			}
			pType := strings.TrimSpace(param.Type)
			if pType == "" {
				pType = "string"
			}

			var enumAny []any
			for _, e := range param.Enum {
				enumAny = append(enumAny, e)
			}

			props.Set(pName, api.ToolProperty{
				Type:        api.PropertyType{pType},
				Description: param.Description,
				Enum:        enumAny,
			})
			if param.Required {
				required = append(required, pName)
			}
		}

		tools = append(tools, api.Tool{
			Type: "function",
			Function: api.ToolFunction{
				Name:        name,
				Description: def.Description,
				Parameters: api.ToolFunctionParameters{
					Type:       "object",
					Properties: &props,
					Required:   required,
				},
			},
		})
	}
	return tools
}

// ExtractToolCalls returns structured tool calls from an Ollama response, or falls back to
// parsing inline JSON tool calls when a model emits raw JSON in Message.Content.
func (tm *ToolManager) ExtractToolCalls(msg api.Message, defs []ToolDefinition) []api.ToolCall {
	if len(msg.ToolCalls) > 0 {
		return msg.ToolCalls
	}

	trimmed := strings.TrimSpace(msg.Content)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil
	}

	var rawCall struct {
		Name       string                 `json:"name"`
		Arguments  map[string]interface{} `json:"arguments"`
		Parameters map[string]interface{} `json:"parameters"`
	}
	if err := json.Unmarshal([]byte(trimmed), &rawCall); err != nil || strings.TrimSpace(rawCall.Name) == "" {
		return nil
	}

	if tm.findDefinition(rawCall.Name, defs) == nil {
		return nil
	}

	argsMap := rawCall.Arguments
	if len(argsMap) == 0 && len(rawCall.Parameters) > 0 {
		argsMap = rawCall.Parameters
	}
	args := api.NewToolCallFunctionArguments()
	for k, v := range argsMap {
		args.Set(k, v)
	}

	tm.logger.Debugf("Parsed inline JSON tool call %q from assistant message content", rawCall.Name)
	return []api.ToolCall{
		{
			Function: api.ToolCallFunction{
				Name:      rawCall.Name,
				Arguments: args,
			},
		},
	}
}

// ExecuteToolCall runs a single requested tool call against its JSON definition and returns the tool Message.
func (tm *ToolManager) ExecuteToolCall(call api.ToolCall, defs []ToolDefinition) api.Message {
	rawArgs := call.Function.Arguments.String()
	tm.logger.Infof("Executing tool call %q with args: %s", call.Function.Name, rawArgs)

	def := tm.findDefinition(call.Function.Name, defs)
	if def == nil {
		var names []string
		for _, d := range defs {
			names = append(names, d.Name)
		}
		output := fmt.Sprintf("Unknown tool %q. Available tools: %s", call.Function.Name, strings.Join(names, ", "))
		tm.logger.Warn(output)
		return api.Message{
			Role:     "tool",
			ToolName: call.Function.Name,
			Content:  output,
		}
	}

	argsMap := make(map[string]any)
	if strings.TrimSpace(rawArgs) != "" && strings.TrimSpace(rawArgs) != "{}" {
		if err := json.Unmarshal([]byte(rawArgs), &argsMap); err != nil {
			tm.logger.Errorf("Failed to unmarshal arguments for tool %q (%s): %v", def.Name, rawArgs, err)
			return api.Message{
				Role:     "tool",
				ToolName: call.Function.Name,
				Content:  "Error parsing tool arguments: " + err.Error(),
			}
		}
	}

	var output string
	switch strings.ToLower(strings.TrimSpace(def.Type)) {
	case "rag":
		output = tm.executeRagTool(*def, argsMap)
	case "http_get", "get", "url", "web", "":
		output = tm.executeHTTPGetTool(*def, argsMap)
	default:
		output = fmt.Sprintf("Unsupported tool type %q configured for tool %q", def.Type, def.Name)
	}

	return api.Message{
		Role:     "tool",
		ToolName: call.Function.Name,
		Content:  output,
	}
}

func (tm *ToolManager) findDefinition(name string, defs []ToolDefinition) *ToolDefinition {
	target := strings.ToLower(strings.TrimSpace(name))
	if target == "" {
		return nil
	}
	for i := range defs {
		if strings.ToLower(strings.TrimSpace(defs[i].Name)) == target {
			return &defs[i]
		}
	}
	return nil
}

func (tm *ToolManager) executeRagTool(def ToolDefinition, args map[string]any) string {
	if tm.ragEngine == nil {
		return "Local RAG knowledge base is not available."
	}

	var query string
	for _, p := range def.Parameters {
		if val, ok := args[p.Name]; ok {
			if s := strings.TrimSpace(fmt.Sprintf("%v", val)); s != "" {
				query = s
				break
			}
		}
	}
	if query == "" {
		for _, k := range []string{"query", "q", "search", "text"} {
			if val, ok := args[k]; ok {
				if s := strings.TrimSpace(fmt.Sprintf("%v", val)); s != "" {
					query = s
					break
				}
			}
		}
	}
	if query == "" {
		for _, val := range args {
			if s := strings.TrimSpace(fmt.Sprintf("%v", val)); s != "" {
				query = s
				break
			}
		}
	}
	if query == "" {
		return "No search query provided to " + def.Name
	}

	tm.logger.Infof("Tool %q querying local RAG index for: %q", def.Name, query)
	contexts, err := tm.ragEngine.Search(query)
	if err != nil {
		tm.logger.Errorf("RAG search failed for %q: %v", query, err)
		return "Failed to search local knowledge base: " + err.Error()
	}
	if len(contexts) == 0 {
		return "No matching documents found in the local knowledge base."
	}
	return strings.Join(contexts, "\n---\n")
}

func (tm *ToolManager) executeHTTPGetTool(def ToolDefinition, args map[string]any) string {
	resolvedURL, redactedURL := tm.resolveToolURL(def, args)
	if resolvedURL == "" {
		return fmt.Sprintf("Tool %q has no target URL configured or provided.", def.Name)
	}

	timeout := 10 * time.Second
	if def.TimeoutMs > 0 {
		timeout = time.Duration(def.TimeoutMs) * time.Millisecond
	}

	tm.logger.Infof("Tool %q executing GET %s", def.Name, redactedURL)
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(resolvedURL)
	if err != nil {
		tm.logger.Errorf("Tool %q GET request failed (%s): %v", def.Name, redactedURL, err)
		return fmt.Sprintf("Failed to execute tool %q: %v", def.Name, err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16384))
	if err != nil {
		tm.logger.Errorf("Tool %q failed reading response body (%s): %v", def.Name, redactedURL, err)
		return fmt.Sprintf("Tool %q failed reading response: %v", def.Name, err)
	}

	bodyText := strings.TrimSpace(string(bodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		tm.logger.Warnf("Tool %q returned non-2xx status %s: %s", def.Name, resp.Status, bodyText)
		return fmt.Sprintf("Tool %q returned HTTP %s: %s", def.Name, resp.Status, bodyText)
	}

	tm.logger.Infof("Tool %q completed successfully (status %s, %d bytes)", def.Name, resp.Status, len(bodyBytes))
	if bodyText != "" {
		return bodyText
	}
	return fmt.Sprintf("Tool %q (%s) executed successfully (HTTP %s).", def.Name, def.Description, resp.Status)
}

func (tm *ToolManager) resolveToolURL(def ToolDefinition, args map[string]any) (resolved string, redacted string) {
	rawURL := strings.TrimSpace(def.URL)
	if rawURL == "" {
		if u, ok := args["url"]; ok {
			rawURL = strings.TrimSpace(fmt.Sprintf("%v", u))
		}
	}
	if rawURL == "" {
		return "", ""
	}

	resolved = rawURL
	redacted = rawURL

	// 1. Substitute any {paramName} placeholders from tool call arguments
	for k, v := range args {
		valStr := strings.TrimSpace(fmt.Sprintf("%v", v))
		for _, ph := range []string{"{{" + k + "}}", "{" + k + "}"} {
			if strings.Contains(resolved, ph) {
				resolved = strings.ReplaceAll(resolved, ph, valStr)
				redacted = strings.ReplaceAll(redacted, ph, valStr)
			}
		}
	}

	// 2. Substitute environment token placeholders ({token}, {{token}}, <token>, %s)
	envKey := strings.TrimSpace(def.TokenEnv)
	token := ""
	if envKey != "" {
		token = os.Getenv(envKey)
	}
	if token == "" {
		for _, fallbackKey := range []string{"SOFTRAINS_SKILL_TOKEN", "SKILL_TOKEN", "SOFTRAINS_TOKEN"} {
			if val := os.Getenv(fallbackKey); val != "" {
				token = val
				break
			}
		}
	}

	for _, placeholder := range []string{"{{token}}", "{token}", "<token>", "%s"} {
		if strings.Contains(resolved, placeholder) {
			resolved = strings.ReplaceAll(resolved, placeholder, token)
			redacted = strings.ReplaceAll(redacted, placeholder, "***")
		}
	}

	// 3. Substitute any remaining {ENV_VAR} placeholders from environment variables
	for {
		start := strings.Index(resolved, "{")
		if start == -1 {
			break
		}
		end := strings.Index(resolved[start:], "}")
		if end == -1 {
			break
		}
		end += start
		key := strings.Trim(resolved[start+1:end], "{}")
		if key == "" {
			break
		}
		val := os.Getenv(key)
		resolved = resolved[:start] + val + resolved[end+1:]
		redacted = strings.ReplaceAll(redacted, "{"+key+"}", "***")
	}

	resolved = os.ExpandEnv(resolved)
	if token != "" && strings.Contains(redacted, token) {
		redacted = strings.ReplaceAll(redacted, token, "***")
	}
	return resolved, redacted
}
