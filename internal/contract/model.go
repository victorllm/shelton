package contract

import "context"

type ModelInfo struct {
	ID                string
	Provider          string
	Model             string
	DisplayName       string
	ContextWindow     int
	MaxOutputTokens   int
	SupportsTools     bool
	SupportsVision    bool
	SupportsReasoning bool
	Priced            bool
	Available         bool
}

type ModelCatalog struct {
	Default string
	Models  []ModelInfo
}

type LastTurn struct {
	RequestedModel string
	ActualProvider string
	ActualModel    string
	FallbackUsed   bool
	CompletedAt    string
}

type ModelState struct {
	Model     string
	SessionID string
	Provider  string
	Source    string
	Busy      bool
	Archived  bool
	Info      *ModelInfo
	LastTurn  *LastTurn
}

type ModelService interface {
	Catalog(ctx context.Context) (ModelCatalog, error)
	State(ctx context.Context, key string) (ModelState, error)
	Switch(ctx context.Context, key, modelSpec string) (ModelState, error)
}
