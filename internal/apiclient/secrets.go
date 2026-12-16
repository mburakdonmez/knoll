package apiclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

func secretPath(team, name string) string {
	return teamPath(team) + "/secrets/" + url.PathEscape(name)
}

func limitQuery(n int) string {
	if n <= 0 {
		return ""
	}
	return "?limit=" + strconv.Itoa(n)
}

// secretsErr turns the 404 of a relay without the secret manager into a
// needs_upgrade error.
func (c *Client) secretsErr(ctx context.Context, err error) error {
	return c.relayFeatureErr(ctx, err, model.RelayFeatureSecrets, "secrets need")
}

// requireRelayFeature is a needs_upgrade error when the relay of c lacks
// feature: an older relay ignores the fields of a newer one. what is the
// subject and verb, like "entrance limits need".
func (c *Client) requireRelayFeature(ctx context.Context, feature, what string) error {
	info, err := c.RelayInfo(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince), feature) {
		return nil
	}
	return &Error{
		Status: http.StatusNotFound, Code: model.ErrNotFound, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("relay %s runs Knoll %s; %s Knoll v%s or newer on the relay. The relay operator must update it",
			c.BaseURL(), displayVersion(info.Version), what, model.RelayFeatureSince[feature]),
	}
}

// relayFeatureErr turns the 404 of a relay without feature into a
// needs_upgrade error. what is the subject and verb, like "secrets need".
func (c *Client) relayFeatureErr(ctx context.Context, err error, feature, what string) error {
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusNotFound ||
		!(strings.HasPrefix(e.Message, "no such endpoint") || e.Message == "404 page not found") {
		return err
	}
	info, ierr := c.RelayInfo(ctx)
	if ierr != nil || slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince), feature) {
		return err
	}
	return &Error{
		Status: e.Status, Code: model.ErrNotFound, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("relay %s runs Knoll %s; %s Knoll v%s or newer on the relay. The relay operator must update it",
			c.BaseURL(), displayVersion(info.Version), what, model.RelayFeatureSince[feature]),
	}
}

func secretsList[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out, err := list[T](ctx, c, path)
	return out, c.secretsErr(ctx, err)
}

func secretsOne[T any](ctx context.Context, c *Client, method, path string, in any) (*T, error) {
	out, err := one[T](ctx, c, method, path, in)
	return out, c.secretsErr(ctx, err)
}

// Secrets lists the secrets of a team that the caller may see. It never
// returns values.
func (c *Client) Secrets(ctx context.Context, team string) ([]model.Secret, error) {
	return secretsList[model.Secret](ctx, c, teamPath(team)+"/secrets")
}

// CreateSecret creates a secret with its first version.
func (c *Client) CreateSecret(ctx context.Context, team string, req model.SecretCreateRequest) (*model.Secret, error) {
	return secretsOne[model.Secret](ctx, c, http.MethodPost, teamPath(team)+"/secrets", req)
}

// GetSecret returns the metadata of one secret.
func (c *Client) GetSecret(ctx context.Context, team, name string) (*model.Secret, error) {
	return secretsOne[model.Secret](ctx, c, http.MethodGet, secretPath(team, name), nil)
}

// UpdateSecret changes the metadata of a secret. A value makes a new version.
func (c *Client) UpdateSecret(ctx context.Context, team, name string, req model.SecretUpdateRequest) (*model.Secret, error) {
	return secretsOne[model.Secret](ctx, c, http.MethodPatch, secretPath(team, name), req)
}

// DeleteSecret deletes a secret and all its versions.
func (c *Client) DeleteSecret(ctx context.Context, team, name string) error {
	return c.secretsErr(ctx, c.del(ctx, secretPath(team, name)))
}

// RevealSecret returns the value of a secret. Version 0 is the current one.
// The relay writes an audit entry.
func (c *Client) RevealSecret(ctx context.Context, team, name string, version int) (*model.SecretValue, error) {
	return secretsOne[model.SecretValue](ctx, c, http.MethodPost, secretPath(team, name)+"/reveal", model.SecretRevealRequest{Version: version})
}

// SecretOTP returns the current code of a TOTP secret (relay feature totp).
// It needs use on the secret, not read. The relay writes an audit entry.
func (c *Client) SecretOTP(ctx context.Context, team, name string) (*model.SecretOTP, error) {
	out, err := one[model.SecretOTP](ctx, c, http.MethodPost, secretPath(team, name)+"/otp", struct{}{})
	if err != nil {
		return nil, c.relayFeatureErr(ctx, c.secretsErr(ctx, err), model.RelayFeatureTOTP, "TOTP codes need")
	}
	return out, nil
}

// SecretVersions lists the kept versions of a secret, newest first.
func (c *Client) SecretVersions(ctx context.Context, team, name string) ([]model.SecretVersion, error) {
	return secretsList[model.SecretVersion](ctx, c, secretPath(team, name)+"/versions")
}

// RestoreSecret makes a new version with the value of an old version.
func (c *Client) RestoreSecret(ctx context.Context, team, name string, version int) (*model.Secret, error) {
	return secretsOne[model.Secret](ctx, c, http.MethodPost, secretPath(team, name)+"/versions/"+strconv.Itoa(version)+"/restore", nil)
}

// SecretAccess returns the rules that match a secret and the actions of each member.
func (c *Client) SecretAccess(ctx context.Context, team, name string) (*model.SecretAccess, error) {
	return secretsOne[model.SecretAccess](ctx, c, http.MethodGet, secretPath(team, name)+"/access", nil)
}

// CreateSecretRule adds a rule on secret:<name>.
func (c *Client) CreateSecretRule(ctx context.Context, team, name string, req model.RuleRequest) (*model.Rule, error) {
	return secretsOne[model.Rule](ctx, c, http.MethodPost, secretPath(team, name)+"/rules", req)
}

// PutSecretRule replaces a rule on secret:<name>.
func (c *Client) PutSecretRule(ctx context.Context, team, name, id string, req model.RuleRequest) (*model.Rule, error) {
	return secretsOne[model.Rule](ctx, c, http.MethodPut, secretPath(team, name)+"/rules/"+url.PathEscape(id), req)
}

// DeleteSecretRule removes a rule on secret:<name>.
func (c *Client) DeleteSecretRule(ctx context.Context, team, name, id string) error {
	return c.secretsErr(ctx, c.del(ctx, secretPath(team, name)+"/rules/"+url.PathEscape(id)))
}

// SecretAudit returns the audit entries of one secret, newest first. A limit
// of 0 takes the relay default.
func (c *Client) SecretAudit(ctx context.Context, team, name string, limit int) ([]model.SecretAuditEntry, error) {
	return secretsList[model.SecretAuditEntry](ctx, c, secretPath(team, name)+"/audit"+limitQuery(limit))
}

// TeamSecretAudit returns the secret audit entries of a whole team (owner or manager).
func (c *Client) TeamSecretAudit(ctx context.Context, team string, limit int) ([]model.SecretAuditEntry, error) {
	return secretsList[model.SecretAuditEntry](ctx, c, teamPath(team)+"/secrets-audit"+limitQuery(limit))
}

// PutDenSecrets replaces the secrets attached to a den. They apply on
// the next start. An empty list detaches all.
func (c *Client) PutDenSecrets(ctx context.Context, node, id string, refs []model.SecretRef) (*model.Den, error) {
	if refs == nil {
		refs = []model.SecretRef{}
	}
	return one[model.Den](ctx, c, http.MethodPut, denPath(node, id)+"/secrets", model.DenSecretsRequest{Secrets: refs})
}

// UseSecretInDen puts one team secret into a running den: the den
// clipboard, a file or typed keys. The answer never holds the value.
func (c *Client) UseSecretInDen(ctx context.Context, node, denID string, req model.SecretUseRequest) (*model.SecretUseResult, error) {
	info, err := c.NodeInfo(ctx, node)
	if err != nil {
		return nil, err
	}
	if !model.HasFeature(info.Version, info.APIFeatures, model.FeatureSecretUse) {
		return nil, &Error{
			Status: http.StatusConflict, Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
			Message: fmt.Sprintf("This node runs Knoll %s. Using a secret in a running den needs Knoll %s on the node. Upgrade it: %s",
				displayVersion(info.Version), model.NodeFeatureSince[model.FeatureSecretUse], UpgradeAdvice(node, info.Version, info.APIFeatures)),
		}
	}
	return one[model.SecretUseResult](ctx, c, http.MethodPost, denPath(node, denID)+"/secrets/use", req)
}

// AdminSecrets returns the state of the master key store (relay operator only).
func (c *Client) AdminSecrets(ctx context.Context) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodGet, "/api/v1/admin/secrets", nil)
}

// AdminRotateSecretsKey adds a new master key and rewraps every version.
func (c *Client) AdminRotateSecretsKey(ctx context.Context) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodPost, "/api/v1/admin/secrets/rotate-key", model.ConfirmRequest{Confirm: true})
}

// AdminMigrateSecrets moves the master key to another store.
func (c *Client) AdminMigrateSecrets(ctx context.Context, req model.SecretsMigrateRequest) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodPost, "/api/v1/admin/secrets/migrate", req)
}

// AdminSecretsStores lists the key stores of the relay host and whether each one works there.
func (c *Client) AdminSecretsStores(ctx context.Context) (*model.SecretsStores, error) {
	return secretsOne[model.SecretsStores](ctx, c, http.MethodGet, "/api/v1/admin/secrets/stores", nil)
}

// AdminUseSecretsStore chooses the key store. The relay stores the choice; a loaded key moves.
func (c *Client) AdminUseSecretsStore(ctx context.Context, req model.SecretsStoreRequest) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodPost, "/api/v1/admin/secrets/store", req)
}

// AdminUnlockSecrets opens the locked file store with its passphrase.
func (c *Client) AdminUnlockSecrets(ctx context.Context, passphrase string) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodPost, "/api/v1/admin/secrets/unlock", model.SecretsUnlockRequest{Passphrase: passphrase})
}

// AdminLockSecrets removes the master key and its passphrase from the relay memory.
func (c *Client) AdminLockSecrets(ctx context.Context) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodPost, "/api/v1/admin/secrets/lock", model.ConfirmRequest{Confirm: true})
}

// AdminExportSecrets returns the master key ring sealed with passphrase.
func (c *Client) AdminExportSecrets(ctx context.Context, passphrase string) (*model.SecretsBackup, error) {
	return secretsOne[model.SecretsBackup](ctx, c, http.MethodPost, "/api/v1/admin/secrets/export", model.SecretsBackupRequest{Passphrase: passphrase})
}

// AdminImportSecrets loads a backup into the key store of the relay.
func (c *Client) AdminImportSecrets(ctx context.Context, req model.SecretsImportRequest) (*model.SecretsStoreStatus, error) {
	return secretsOne[model.SecretsStoreStatus](ctx, c, http.MethodPost, "/api/v1/admin/secrets/import", req)
}

// AdminSecretAudit returns secret audit entries of the whole relay. Empty
// team and secret match all.
func (c *Client) AdminSecretAudit(ctx context.Context, team, secret string, limit int) ([]model.SecretAuditEntry, error) {
	q := url.Values{}
	if team != "" {
		q.Set("team", team)
	}
	if secret != "" {
		q.Set("secret", secret)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/api/v1/admin/secrets/audit"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return secretsList[model.SecretAuditEntry](ctx, c, path)
}
