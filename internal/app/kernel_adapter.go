package app

import (
	"context"

	"shelton/internal/app/kernel"
	"shelton/internal/store/sqlite"
)

type kernelStoreAdapter struct{ *sqlite.Store }

func (a kernelStoreAdapter) Binding(ctx context.Context, key string) (kernel.Binding, error) {
	binding, err := a.Store.Binding(ctx, key)
	if err != nil {
		return kernel.Binding{}, err
	}
	return kernel.Binding{SessionKey: binding.SessionKey, ConversationID: binding.ConversationID,
		ActiveSessionID: binding.ActiveSessionID, UserID: binding.UserID,
		UpdatedAt: binding.UpdatedAt}, nil
}
