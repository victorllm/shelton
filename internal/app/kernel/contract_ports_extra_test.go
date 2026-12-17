package kernel

import (
	"context"
	"testing"

	"shelton/internal/contract"
)

func TestContractServicesInterfaceCompatibility(t *testing.T) {
	var _ interface {
		Catalog(context.Context) (contract.ModelCatalog, error)
	} = fakeCatalog{}
}
