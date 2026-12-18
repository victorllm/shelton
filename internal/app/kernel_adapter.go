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

func toKernelBinding(b sqlite.Binding) kernel.Binding {
	return kernel.Binding{SessionKey: b.SessionKey, ConversationID: b.ConversationID,
		ActiveSessionID: b.ActiveSessionID, UserID: b.UserID, UpdatedAt: b.UpdatedAt}
}

func fromKernelBinding(b kernel.Binding) sqlite.Binding {
	return sqlite.Binding{SessionKey: b.SessionKey, ConversationID: b.ConversationID,
		ActiveSessionID: b.ActiveSessionID, UserID: b.UserID, UpdatedAt: b.UpdatedAt}
}
