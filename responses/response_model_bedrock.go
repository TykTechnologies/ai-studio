package responses

// BedrockConverseResponse represents the JSON response from the Bedrock Converse API.
// Used by AnalyzeResponse to extract token usage for analytics.
type BedrockConverseResponse struct {
	Output struct {
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Text string `json:"text,omitempty"`
			} `json:"content"`
		} `json:"message"`
	} `json:"output"`
	StopReason string `json:"stopReason"`
	Usage      struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
		TotalTokens  int `json:"totalTokens"`
		// Prompt caching: Bedrock counts these apart from InputTokens.
		CacheReadInputTokens  int `json:"cacheReadInputTokens"`
		CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
		// CacheDetails splits CacheWriteInputTokens by cache TTL.
		CacheDetails []BedrockCacheDetail `json:"cacheDetails"`
	} `json:"usage"`
	Metrics struct {
		LatencyMs int `json:"latencyMs"`
	} `json:"metrics"`
}

// BedrockCacheDetail is one entry of a Converse usage's cacheDetails: the
// tokens written to the cache with one TTL ("5m" or "1h").
type BedrockCacheDetail struct {
	InputTokens int    `json:"inputTokens"`
	TTL         string `json:"ttl"`
}

// BedrockCacheWrite1hTokens returns the tokens a Converse usage's
// cacheDetails says were written with the 1 hour TTL (0 without it).
func BedrockCacheWrite1hTokens(details []BedrockCacheDetail) int {
	n := 0
	for _, d := range details {
		if d.TTL == "1h" {
			n += d.InputTokens
		}
	}
	return n
}

func (r *BedrockConverseResponse) GetPromptTokens() int {
	return r.Usage.InputTokens
}

func (r *BedrockConverseResponse) GetResponseTokens() int {
	return r.Usage.OutputTokens
}

func (r *BedrockConverseResponse) GetChoiceCount() int {
	if len(r.Output.Message.Content) > 0 {
		return 1
	}
	return 0
}

func (r *BedrockConverseResponse) GetToolCount() int {
	return 0
}

func (r *BedrockConverseResponse) GetModel() string {
	return ""
}

func (r *BedrockConverseResponse) GetCacheWritePromptTokens() int {
	return r.Usage.CacheWriteInputTokens
}

func (r *BedrockConverseResponse) GetCacheReadPromptTokens() int {
	return r.Usage.CacheReadInputTokens
}

func (r *BedrockConverseResponse) GetCacheWrite1hPromptTokens() int {
	return BedrockCacheWrite1hTokens(r.Usage.CacheDetails)
}

// BedrockConverseStreamMetadataEvent represents the metadata event in a ConverseStream response.
// This is the final event containing token usage, sent as SSE by the SDK-mediated streaming proxy.
type BedrockConverseStreamMetadataEvent struct {
	Usage struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
		TotalTokens  int `json:"totalTokens"`
	} `json:"usage"`
	Metrics struct {
		LatencyMs int `json:"latencyMs"`
	} `json:"metrics"`
}

// BedrockConverseStreamContentBlockDelta represents a content block delta in a ConverseStream response.
type BedrockConverseStreamContentBlockDelta struct {
	ContentBlockIndex int `json:"contentBlockIndex"`
	Delta             struct {
		Text string `json:"text,omitempty"`
	} `json:"delta"`
}
