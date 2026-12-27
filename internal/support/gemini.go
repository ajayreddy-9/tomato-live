package support

import (
	"context"
	"errors"
	"google.golang.org/genai"
)

// Gemini selects a support tool using constrained function calling.
type Gemini struct {
	client *genai.Client
	model  string
}

// NewGemini returns a nil selector for local fallback when no key is configured.
func NewGemini(ctx context.Context, key, model string) (Selector, error) {
	if key == "" {
		return nil, nil
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{APIKey: key, Backend: genai.BackendGeminiAPI})
	if err != nil {
		return nil, err
	}
	return Gemini{client, model}, nil
}

// Choose accepts exactly one argument-free tool call.
func (g Gemini) Choose(ctx context.Context, q string) (string, error) {
	res, err := g.client.Models.GenerateContent(ctx, g.model, genai.Text(q), &genai.GenerateContentConfig{
		SystemInstruction: genai.NewContentFromText("Select exactly one read-only tool for the authenticated customer's current order. Never supply arguments, IDs or an answer.", genai.RoleUser),
		Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
			{Name: snapshot, Description: "Read current order status, rider location and ETA for where or when questions."},
			{Name: diagnostics, Description: "Explain why an order is late or delayed from observed order timings and dispatch evidence."},
		}}},
		ToolConfig: &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeAny, AllowedFunctionNames: []string{snapshot, diagnostics}}},
	})
	if err != nil {
		return "", err
	}
	calls := res.FunctionCalls()
	if len(calls) != 1 || len(calls[0].Args) != 0 {
		return "", errors.New("unexpected tool call")
	}
	return calls[0].Name, nil
}
