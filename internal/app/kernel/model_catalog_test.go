package kernel

import (
	"context"
	"testing"

	"shelton/internal/contract"
)

type fakeCatalog struct{}

func (fakeCatalog) Catalog(context.Context) (contract.ModelCatalog, error) {
	return contract.ModelCatalog{Default: "local/model"}, nil
}
func (fakeCatalog) Info(spec string) contract.ModelInfo { return contract.ModelInfo{ID: spec} }

func TestModelCatalogPortContract(t *testing.T) {
	var catalog ModelCatalog = fakeCatalog{}
	got, err := catalog.Catalog(context.Background())
	if err != nil || got.Default != "local/model" {
		t.Fatalf("Catalog = %+v, %v", got, err)
	}
	if info := catalog.Info("local/model"); info.ID != "local/model" {
		t.Fatalf("Info = %+v", info)
	}
}

func TestModelCatalogInfoStable(t *testing.T) {
	catalog := fakeCatalog{}
	if catalog.Info("local/model").ID != "local/model" {
		t.Fatal("model info mismatch")
	}
}
