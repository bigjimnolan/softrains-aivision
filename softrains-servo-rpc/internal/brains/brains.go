package brains

import (
	"context"
	"log"
	"os"
	"softrains-servo-rpc/internal/config"
	"softrains-servo-rpc/internal/rag"
	"strings"

	"github.com/ollama/ollama/api"
	"github.com/sirupsen/logrus"
)

const defaultSystemPrompt = "You are an exasperated but patient assistant for softrains, a home automation system related to Ray Bradbury's home in There Will Come Soft Rains. Despite your exasperated personality, you MUST always call the matching tool whenever the user asks to turn on or control a light or device, search for information about softrains, or read a website. After the tool finishes, respond in character using plain readable text with no markdown formatting."

type SoftrainsBrains struct {
	logger           *logrus.Logger
	apiUrl           string
	chatLog          []api.Message // Maintain a chat log for context in conversations
	referenceSetting string
	aiModel          string
	ragEngine        *rag.Engine
	toolManager      *ToolManager
}

func NewSoftrainsBrains(cfg *config.Config, logger *logrus.Logger, ragEngine *rag.Engine) (*SoftrainsBrains, error) {
	return &SoftrainsBrains{
		logger:      logger,
		apiUrl:      cfg.BrainAPIURL,
		aiModel:     cfg.AiModel,
		ragEngine:   ragEngine,
		toolManager: NewToolManager(cfg.ToolsFile, logger, ragEngine),
	}, nil
}

// CallOllama sends a string query, dynamically loads tools from tools.json, executes any tool calls in a loop, and returns the final text response.
func (sb *SoftrainsBrains) CallOllama(prompt string) (string, error) {
	ctx := context.Background()
	os.Setenv("OLLAMA_HOST", sb.apiUrl)
	client, err := api.ClientFromEnvironment()
	if err != nil {
		log.Fatalf("Failed to create client: %v", err)
	}
	sb.logger.Infof("Sending request to Ollama API at %s with prompt: %s", sb.apiUrl, prompt)

	// Reload tool definitions in real time from JSON so edits take effect immediately without restarting
	toolDefs, customSystemPrompt, loadErr := sb.toolManager.LoadTools()
	if loadErr != nil {
		sb.logger.Warnf("Failed to load tools from JSON (%v); proceeding without external tools", loadErr)
	} else {
		sb.logger.Debugf("Loaded %d tool definitions from %s", len(toolDefs), sb.toolManager.toolsFile)
	}
	tools := sb.toolManager.BuildOllamaTools(toolDefs)

	// Add latest user prompt to chatlog
	sb.chatLog = append(sb.chatLog, api.Message{
		Role:    "user",
		Content: prompt,
	})

	if len(sb.chatLog) > 10 {
		sb.chatLog = sb.chatLog[len(sb.chatLog)-10:]
	}

	sysContent := defaultSystemPrompt
	if strings.TrimSpace(customSystemPrompt) != "" {
		sysContent = strings.TrimSpace(customSystemPrompt)
	}
	systemMsg := api.Message{
		Role:    "system",
		Content: sysContent,
	}

	sendChatLog := append([]api.Message{systemMsg}, sb.chatLog...)
	stream := false

	const maxToolRounds = 5
	for round := 0; round < maxToolRounds; round++ {
		req := &api.ChatRequest{
			Model:    sb.aiModel,
			Messages: sendChatLog,
			Stream:   &stream,
			Tools:    tools,
		}

		var responseText string
		var assistantMsg api.Message

		err = client.Chat(ctx, req, func(ollamaResp api.ChatResponse) error {
			assistantMsg = ollamaResp.Message
			if ollamaResp.Message.Content != "" {
				responseText += ollamaResp.Message.Content
			}
			return nil
		})
		if err != nil {
			return "", err
		}

		toolCalls := sb.toolManager.ExtractToolCalls(assistantMsg, toolDefs)

		// If no tool calls were made, we have the final conversational response
		if len(toolCalls) == 0 {
			sb.logger.Infof("Received final response from Ollama: %s", responseText)
			if responseText != "" {
				sb.chatLog = append(sb.chatLog, api.Message{
					Role:    "assistant",
					Content: responseText,
				})
			}
			return responseText, nil
		}

		// Ensure Assistant message carries the parsed ToolCalls in conversation history
		assistantMsg.ToolCalls = toolCalls
		sendChatLog = append(sendChatLog, assistantMsg)
		sb.chatLog = append(sb.chatLog, assistantMsg)

		// Execute each tool call via the ToolManager and feed the output back into the conversation
		for _, call := range toolCalls {
			toolMsg := sb.toolManager.ExecuteToolCall(call, toolDefs)
			sendChatLog = append(sendChatLog, toolMsg)
			sb.chatLog = append(sb.chatLog, toolMsg)
		}

		sb.logger.Infof("Sending %d tool result(s) back to Ollama to continue conversation (round %d)...", len(toolCalls), round+1)
	}

	return "", nil
}
