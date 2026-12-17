package kernel

import "testing"

func TestContractServicesBundleShape(t *testing.T) {
	var services ContractServices
	if services.Session != nil || services.Model != nil || services.Command != nil {
		t.Fatal("zero ContractServices bundle must be empty")
	}
}

func TestContractPortInterfacesExist(t *testing.T) {
	var _ ContractServices
	var catalog ModelCatalog = fakeCatalog{}
	if catalog.Info("x").ID != "x" {
		t.Fatal("model catalog port mismatch")
	}
}

func TestContractServicesZeroValueAccessors(t *testing.T) {
	var services ContractServices
	if services.Session != nil || services.Model != nil || services.Command != nil {
		t.Fatal("contract services must be empty zero value")
	}
}
