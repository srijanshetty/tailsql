// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package llmreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// bedrockToolName is the tool the model is required to call with its verdict.
const bedrockToolName = "verdict"

// bedrockMaxTokens bounds the length of the model's reply.
const bedrockMaxTokens = 1024

// BedrockOptions configure a Bedrock Converse provider.
type BedrockOptions struct {
	// The Bedrock model or inference profile ID (required), for example
	// "eu.anthropic.claude-sonnet-5-5".
	Model string

	// The base URL of a gateway serving the Bedrock runtime API without AWS
	// request signing, such as Tailscale Aperture's "http://ai/bedrock". The
	// provider sends requests to BaseURL + "/model/{Model}/converse".
	BaseURL string

	// The HTTP client to use. If nil, http.DefaultClient is used.
	HTTPClient *http.Client
}

// Bedrock is a Provider that uses the Bedrock Converse API through an
// unauthenticated gateway. Converse has no JSON response format, so the
// model is offered a single tool whose input schema is the verdict schema, and
// the tool input is returned as the reply. Tool choice is left to the model,
// because some models (such as Claude Sonnet 5.5) reject a forced tool choice;
// if the model replies in text instead, the text is returned for the reviewer
// to parse.
type Bedrock struct {
	opts BedrockOptions
}

// NewBedrock constructs a Bedrock Converse provider.
func NewBedrock(opts BedrockOptions) *Bedrock {
	opts.BaseURL = strings.TrimSuffix(opts.BaseURL, "/")
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}
	return &Bedrock{opts: opts}
}

// NewApertureBedrock constructs a provider that reaches Bedrock models through
// Tailscale Aperture. The host is the Aperture address on the tailnet, for
// example "http://ai". Aperture identifies the caller by its Tailscale
// identity, so the client must reach Aperture from the node whose identity
// should be used (see tsnet.Server.HTTPClient).
func NewApertureBedrock(host, model string, client *http.Client) *Bedrock {
	return NewBedrock(BedrockOptions{
		Model:      model,
		BaseURL:    strings.TrimSuffix(host, "/") + "/bedrock",
		HTTPClient: client,
	})
}

type converseText struct {
	Text string `json:"text"`
}

type converseMessage struct {
	Role    string         `json:"role"`
	Content []converseText `json:"content"`
}

type converseRequest struct {
	System          []converseText    `json:"system"`
	Messages        []converseMessage `json:"messages"`
	InferenceConfig struct {
		MaxTokens int `json:"maxTokens"`
	} `json:"inferenceConfig"`
	ToolConfig map[string]any `json:"toolConfig"`
}

type converseResponse struct {
	Output struct {
		Message struct {
			Content []struct {
				Text    *string `json:"text"`
				ToolUse *struct {
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"toolUse"`
			} `json:"content"`
		} `json:"message"`
	} `json:"output"`
	StopReason string `json:"stopReason"`
}

// Complete implements Provider.
func (b *Bedrock) Complete(ctx context.Context, system, user string, schema map[string]any) (string, error) {
	if b.opts.Model == "" {
		return "", errors.New("no model specified")
	}
	if b.opts.BaseURL == "" {
		return "", errors.New("no base URL specified")
	}

	var req converseRequest
	req.System = []converseText{{Text: system + "\n\nReport your verdict by calling the " + bedrockToolName + " tool."}}
	req.Messages = []converseMessage{{Role: "user", Content: []converseText{{Text: user}}}}
	req.InferenceConfig.MaxTokens = bedrockMaxTokens
	req.ToolConfig = map[string]any{
		"tools": []any{map[string]any{
			"toolSpec": map[string]any{
				"name":        bedrockToolName,
				"description": "Report the verdict on the query.",
				"inputSchema": map[string]any{"json": schema},
			},
		}},
		"toolChoice": map[string]any{"auto": map[string]any{}},
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}

	endpoint := b.opts.BaseURL + "/model/" + url.PathEscape(b.opts.Model) + "/converse"
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	hreq.Header.Set("Content-Type", "application/json")

	hrsp, err := b.opts.HTTPClient.Do(hreq)
	if err != nil {
		return "", err
	}
	defer hrsp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(hrsp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if hrsp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("bedrock converse: %s: %s", hrsp.Status, bytes.TrimSpace(data))
	}

	var rsp converseResponse
	if err := json.Unmarshal(data, &rsp); err != nil {
		return "", fmt.Errorf("decode response: %w", err)
	}
	switch rsp.StopReason {
	case "tool_use", "end_turn":
		// OK
	case "guardrail_intervened", "content_filtered", "refusal":
		return "", ErrDeclined
	default:
		return "", fmt.Errorf("unexpected stop reason %q", rsp.StopReason)
	}
	var text strings.Builder
	for _, c := range rsp.Output.Message.Content {
		if c.ToolUse != nil && c.ToolUse.Name == bedrockToolName {
			return string(c.ToolUse.Input), nil
		}
		if c.Text != nil {
			text.WriteString(*c.Text)
		}
	}
	if text.Len() > 0 {
		return text.String(), nil
	}
	return "", errors.New("response has no verdict")
}
