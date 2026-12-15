package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/session"
)

const sessionDeleteOnlineTimeout = 5 * time.Minute

// SessionDeleteOnline previews or deletes one conversation through a running
// `shelton serve`. A session id is resolved to its binding key with the
// read-only `session show` path before the request; an unknown identifier and
// an unreachable runtime are reported distinctly so the CLI can point at the
// offline mode.
func SessionDeleteOnline(ctx context.Context, options SessionDeleteOnlineOptions, identifier string,
	dryRun, confirm bool,
) (localapi.SessionDeleteResult, error) {
	if ctx == nil {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "session id or key is empty")
	}
	if !dryRun && !confirm {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "confirm is required to delete a session")
	}
	key, err := resolveOnlineDeleteKey(ctx, options, identifier)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	client, endpoint, err := attachClient(AttachOptions{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
		Version:    options.Version,
		Socket:     options.Socket,
		ServerURL:  options.ServerURL,
		Token:      options.Token,
		TokenFile:  options.TokenFile,
	}, res)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	defer client.CloseIdleConnections()

	healthCtx, cancelHealth := context.WithTimeout(ctx, attachHealthTimeout)
	_, healthErr := client.Health(healthCtx)
	cancelHealth()
	if healthErr != nil {
		return localapi.SessionDeleteResult{}, model.WrapErrorf(model.CodeUnavailable,
			"app.session.delete_online", healthErr,
			"no running Shelton runtime at %s; stop `shelton serve` and delete offline without --online, or start serve",
			endpoint)
	}

	requestCtx, cancel := context.WithTimeout(ctx, sessionDeleteOnlineTimeout)
	defer cancel()
	result, err := client.DeleteSession(requestCtx, key, localapi.SessionDeleteRequest{
		Confirm: confirm,
		DryRun:  dryRun,
	})
	if err != nil {
		code := model.CodeUnavailable
		var apiErr *localapi.APIError
		if errors.As(err, &apiErr) && apiErr.Code != "" {
			code = model.ErrorCode(apiErr.Code)
		}
		return localapi.SessionDeleteResult{}, model.WrapErrorf(code,
			"app.session.delete_online", err, "delete session %q through %s", key, endpoint)
	}
	return result, nil
}

// resolveOnlineDeleteKey turns a session id or binding key into the key the
// runtime endpoint addresses. A valid key is used as-is; anything else is
// looked up read-only, which also works while serve is running.
func resolveOnlineDeleteKey(ctx context.Context, options SessionDeleteOnlineOptions,
	identifier string,
) (string, error) {
	if err := session.ValidateKey(identifier); err == nil {
		return identifier, nil
	}
	detail, err := SessionShowCLI(ctx, options.SessionCLIOptions, identifier)
	if err != nil {
		return "", err
	}
	keys := append([]string(nil), detail.Session.SessionKeys...)
	if len(keys) == 0 {
		for _, binding := range detail.Bindings {
			keys = append(keys, binding.SessionKey)
		}
	}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if err := session.ValidateKey(key); err != nil {
			continue
		}
		return key, nil
	}
	return "", model.NewError(model.CodeConflict, "app.session.delete_online",
		fmt.Sprintf("session %q has no usable binding key; stop `shelton serve` and delete offline with --conversation %s",
			identifier, detail.Conversation.ID))
}
