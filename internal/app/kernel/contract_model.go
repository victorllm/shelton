package kernel

import (
	"context"

	"shelton/internal/contract"
)

// ModelServiceDeps supplies the model catalog/state operations to the contract
// model service.
type ModelServiceDeps struct {
	Catalog func(ctx context.Context) (contract.ModelCatalog, error)
	State   func(ctx context.Context, key string) (contract.ModelState, error)
	Switch  func(ctx context.Context, key, spec string) error
}

type contractModelService struct{ deps ModelServiceDeps }

func NewContractModelService(deps ModelServiceDeps) contract.ModelService {
	return contractModelService{deps: deps}
}

func (s contractModelService) Catalog(ctx context.Context) (contract.ModelCatalog, error) {
	return s.deps.Catalog(ctx)
}

func (s contractModelService) State(ctx context.Context, key string) (contract.ModelState, error) {
	return s.deps.State(ctx, key)
}

func (s contractModelService) Switch(ctx context.Context, key, modelSpec string) (contract.ModelState, error) {
	if err := s.deps.Switch(ctx, key, modelSpec); err != nil {
		return contract.ModelState{}, err
	}
	return s.deps.State(ctx, key)
}

var _ contract.ModelService = contractModelService{}
