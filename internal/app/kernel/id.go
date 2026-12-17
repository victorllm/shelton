package kernel

import (
	"crypto/rand"
	"encoding/hex"

	"shelton/internal/model"
)

// NewID returns a random opaque identifier with the given prefix.
func NewID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "kernel.id", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}
