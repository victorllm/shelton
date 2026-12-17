package kernel

import "testing"

func TestContractServicesBundleShape(t *testing.T) {
	var services ContractServices
	if services.Session != nil || services.Model != nil || services.Command != nil {
		t.Fatal("zero ContractServices bundle must be empty")
	}
}
