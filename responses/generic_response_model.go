package responses

type GenericResponse struct {
	Model                  string
	Choices                int
	ToolCalls              int
	PromptTokens           int
	CompletionTokens       int
	CacheWritePromptTokens int
	CacheReadPromptTokens  int
	// CacheWrite1hPromptTokens is how many of CacheWritePromptTokens were
	// written with the 1 hour cache TTL, 12 hours for OpenAI (models.ICacheTTLResponse).
	CacheWrite1hPromptTokens int
	// ReasoningTokens is how many of CompletionTokens were reasoning, nil
	// when the vendor did not say (models.IReasoningResponse).
	ReasoningTokens *int
	// PromptMissing and CompletionMissing say that the vendor's count could
	// not be read, so a zero is not its own (models.IPartialUsageResponse).
	PromptMissing     bool
	CompletionMissing bool
}

// MissingUsage reports which counts could not be read.
func (o *GenericResponse) MissingUsage() (prompt, completion bool) {
	return o.PromptMissing, o.CompletionMissing
}

func (o *GenericResponse) GetPromptTokens() int {
	return o.PromptTokens
}

func (o *GenericResponse) GetResponseTokens() int {
	return o.CompletionTokens
}

func (o *GenericResponse) GetChoiceCount() int {
	return o.Choices
}

func (o *GenericResponse) GetToolCount() int {
	return o.ToolCalls
}

func (o *GenericResponse) GetModel() string {
	return o.Model
}

func (o *GenericResponse) GetCacheWritePromptTokens() int {
	return o.CacheWritePromptTokens
}

func (o *GenericResponse) GetCacheReadPromptTokens() int {
	return o.CacheReadPromptTokens
}

func (o *GenericResponse) GetCacheWrite1hPromptTokens() int {
	return o.CacheWrite1hPromptTokens
}

func (o *GenericResponse) GetReasoningTokens() *int {
	return o.ReasoningTokens
}
