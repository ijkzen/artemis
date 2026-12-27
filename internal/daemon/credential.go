package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/secret"
	"github.com/ijkzen/artemis/protocol"
)

// errSecretStoreUnavailable is the uniform answer of every credential route
// when no store could be opened. It carries no configuration detail.
func errSecretStoreUnavailable() error {
	return apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
		"secret_store_unavailable", "credential store unavailable")
}

// credentialKey maps the path parameters to a store key. The generated server
// has already validated the shape; this is the single validation the store
// repeats.
func credentialKey(scope protocol.CredentialScope, id string) (credential.Key, error) {
	key, err := credential.NewKey(string(scope), id)
	if err != nil {
		return credential.Key{}, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_params", "invalid credential parameters")
	}
	return key, nil
}

// credentialError maps a store failure to the wire error. The store's errors
// never carry a value.
func credentialError(err error) error {
	switch {
	case errors.Is(err, credential.ErrNotFound):
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound,
			"credential_not_found", "credential not found")
	case errors.Is(err, credential.ErrInvalidKey), errors.Is(err, credential.ErrInvalidValue):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid credential value")
	case errors.Is(err, credential.ErrUnavailable):
		return errSecretStoreUnavailable()
	default:
		return err
	}
}

// GetCredential implements GET /api/v1/credentials/{scope}/{id}. It reports
// whether a credential exists and never returns its value.
func (h *Handler) GetCredential(ctx context.Context, params protocol.GetCredentialParams) (*protocol.CredentialRef, error) {
	key, err := credentialKey(params.Scope, params.ID)
	if err != nil {
		return nil, err
	}
	if h.credentials == nil {
		return nil, errSecretStoreUnavailable()
	}
	if _, err := h.credentials.Get(ctx, key); err != nil {
		return nil, credentialError(err)
	}
	return &protocol.CredentialRef{
		Scope: protocol.CredentialScope(key.Scope()),
		ID:    key.ID(),
		Name:  key.Name(),
	}, nil
}

// PutCredential implements PUT /api/v1/credentials/{scope}/{id}. The value is
// stored and never echoed, logged, or returned.
func (h *Handler) PutCredential(ctx context.Context, req *protocol.CredentialWriteRequest, params protocol.PutCredentialParams) error {
	key, err := credentialKey(params.Scope, params.ID)
	if err != nil {
		return err
	}
	if h.credentials == nil {
		return errSecretStoreUnavailable()
	}
	if req == nil {
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body")
	}
	if err := h.credentials.Set(ctx, key, secret.New(req.Value)); err != nil {
		return credentialError(err)
	}
	if h.providers != nil {
		h.providers.Invalidate()
	}
	if h.publish != nil {
		h.publish(protocol.EventCredentialsChanged, "", "", &protocol.CredentialsChangedData{
			Scope: string(params.Scope), ID: params.ID,
		})
	}
	h.security("credential.stored", "credential", key.Name())
	return nil
}

// DeleteCredential implements DELETE /api/v1/credentials/{scope}/{id}.
func (h *Handler) DeleteCredential(ctx context.Context, params protocol.DeleteCredentialParams) error {
	key, err := credentialKey(params.Scope, params.ID)
	if err != nil {
		return err
	}
	if h.credentials == nil {
		return errSecretStoreUnavailable()
	}
	if err := h.credentials.Delete(ctx, key); err != nil {
		return credentialError(err)
	}
	if h.providers != nil {
		h.providers.Invalidate()
	}
	if h.publish != nil {
		h.publish(protocol.EventCredentialsChanged, "", "", &protocol.CredentialsChangedData{
			Scope: string(params.Scope), ID: params.ID,
		})
	}
	h.security("credential.deleted", "credential", key.Name())
	return nil
}
