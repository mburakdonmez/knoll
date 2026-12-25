package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// RevealTool is listed only for callers who may read a secret.
const RevealTool = "reveal_secret"

// secretView is what list_secrets shows of a secret. It never has the value.
type secretView struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Tags        []string   `json:"tags"`
	Version     int        `json:"version"`
	Binary      bool       `json:"binary,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`
	Allowed     []string   `json:"allowed"`
	// Kind is plain or totp. TOTP is the public part of a totp secret.
	Kind string          `json:"kind,omitempty"`
	TOTP *model.TOTPInfo `json:"totp,omitempty"`
}

type listSecretsInput struct {
	Team string `json:"team,omitempty" jsonschema:"Team id or slug (list_teams). Optional: the team of the profile."`
}

type attachSecretInput struct {
	Node    string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node."`
	Den     string `json:"den" jsonschema:"Den id or name."`
	Secret  string `json:"secret" jsonschema:"Secret name (list_secrets). You need the use action on it."`
	Env     string `json:"env,omitempty" jsonschema:"Environment variable name, for example DB_PASSWORD. Give env or file, not both."`
	File    string `json:"file,omitempty" jsonschema:"File name in /run/knoll/secrets, for example tls.key. Give env or file, not both."`
	Version int    `json:"version,omitempty" jsonschema:"Pin a version. Optional: 0 takes the current version at each start."`
}

type revealSecretInput struct {
	Team    string `json:"team,omitempty" jsonschema:"Team id or slug. Optional: the team of the profile."`
	Secret  string `json:"secret" jsonschema:"Secret name."`
	Version int    `json:"version,omitempty" jsonschema:"Version. Optional: 0 is the current version."`
}

type secretOTPInput struct {
	Team   string `json:"team,omitempty" jsonschema:"Team id or slug. Optional: the team of the profile."`
	Secret string `json:"secret" jsonschema:"Name of a TOTP secret (list_secrets, kind totp). You need the use action on it, not read."`
}

type useSecretInput struct {
	Node           string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node."`
	Den            string `json:"den" jsonschema:"Den id or name. It must run."`
	Secret         string `json:"secret" jsonschema:"Secret name (list_secrets). You need the use action on it, not read."`
	Team           string `json:"team,omitempty" jsonschema:"Team id or slug of the secret. Optional: the team of the den, the only team that works."`
	Action         string `json:"action" jsonschema:"clipboard: the den clipboard (desktop dens). file: a file with mode 0600. type: type the value on the den display (desktop dens)."`
	Path           string `json:"path,omitempty" jsonschema:"file only. Default /tmp/knoll-secret-<secret>. Else /run/knoll/secrets/<name>, or an absolute path in /tmp/ or /home/knoll/."`
	DeleteAfterSec int    `json:"delete_after_sec,omitempty" jsonschema:"file only. Delete the file after this many seconds: 0 keeps it, else 5 to 86400."`
	ClearAfterSec  int    `json:"clear_after_sec,omitempty" jsonschema:"clipboard only. Clear the clipboard after this many seconds: 0 keeps the value, else 5 to 86400."`
	Value          string `json:"value,omitempty" jsonschema:"TOTP secrets only: otp (default) puts the current code, secret puts the stored otpauth URI. Plain secrets ignore it. With otp the clipboard is cleared and the file deleted when the code expires, or after the given delay if that is sooner."`
}

// teamOf returns the relay client and team of a secret call.
func teamOf(ctx context.Context, t *apiclient.Target, team string) (*apiclient.Client, string, error) {
	c, err := t.Relay()
	if err != nil {
		return nil, "", fmt.Errorf("secrets live in a team on a relay: %w", err)
	}
	if team != "" {
		return c.WithTeam(team), team, nil
	}
	ref, err := apiclient.TeamRef(ctx, c)
	return c, ref, err
}

// canReveal reports whether the caller has read on at least one secret of the team.
func canReveal(ctx context.Context, src ClientSource) bool {
	t, err := src(ctx)
	if err != nil {
		return false
	}
	c, team, err := teamOf(ctx, t, "")
	if err != nil {
		return false
	}
	list, err := c.Secrets(ctx, team)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(s model.Secret) bool { return slices.Contains(s.Allowed, model.ActionRead) })
}

// hideReveal drops reveal_secret from tools/list when the caller may not read any secret.
func hideReveal(src ClientSource) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil || method != "tools/list" {
				return res, err
			}
			lr, ok := res.(*sdk.ListToolsResult)
			if !ok || !slices.ContainsFunc(lr.Tools, func(t *sdk.Tool) bool { return t.Name == RevealTool }) || canReveal(ctx, src) {
				return res, err
			}
			out := *lr
			out.Tools = slices.DeleteFunc(slices.Clone(lr.Tools), func(t *sdk.Tool) bool { return t.Name == RevealTool })
			return &out, nil
		}
	}
}

func registerSecrets(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "list_secrets",
		Description: "List the team secrets you may see: name, description, tags, version, expiry, kind (plain or totp, with issuer, account, digits and period) and your allowed actions. Never the values. " +
			"To give a den a secret, call attach_secret_to_den (next start) or use_secret_in_den (running den) with a secret that has use in allowed. " +
			"For the current code of a totp secret, call get_secret_otp.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, listSecrets))

	sdk.AddTool(s, &sdk.Tool{
		Name: "attach_secret_to_den",
		Description: "Attach a team secret to a den as an environment variable (in /run/knoll/secrets.env, which login shells read) " +
			"or as a file in /run/knoll/secrets. The value goes to the den at its next start and never to you. " +
			"Other attached secrets stay. An env or file of the same name is replaced. Restart the den (stop_den, start_den) to apply it now. " +
			"A TOTP secret attaches the stored otpauth URI (the seed), not a code, because a code expires in seconds. " +
			"A tool in the den can make codes from it, for example oathtool --totp -b <seed>.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[attachSecretInput](func(p map[string]*jsonschema.Schema) { p["version"].Minimum = new(0.0) }),
	}, bind(src, attachSecret))

	sdk.AddTool(s, &sdk.Tool{
		Name: RevealTool,
		Description: "Discouraged: prefer attach_secret_to_den or use_secret_in_den, which never show the value to the agent. " +
			"Returns the value of a team secret. It needs the read action, and the relay writes an audit entry with your name.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[revealSecretInput](func(p map[string]*jsonschema.Schema) { p["version"].Minimum = new(0.0) }),
	}, bindTarget(src, revealSecret))

	sdk.AddTool(s, &sdk.Tool{
		Name: "use_secret_in_den",
		Description: "Put a team secret into a running den now: in its clipboard, in a file (mode 0600, owner knoll), or typed on its display. " +
			"The value goes from the relay to the den and stays there. It never comes to you. You need use on the den and use on the secret, not read. " +
			"For a TOTP secret, value otp (default) puts the current code and value secret puts the otpauth URI. " +
			"The answer has the path, the delete or clear time, the number of keys typed and, for a code, its expiry. " +
			`For a file, read it in the den without printing it, for example export DB_PASSWORD="$(cat /tmp/knoll-secret-db-password)".`,
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: schema[useSecretInput](func(p map[string]*jsonschema.Schema) {
			p["action"].Enum = enum(model.SecretUseClipboard, model.SecretUseFile, model.SecretUseType)
			p["value"].Enum = enum(model.SecretValueOTP, model.SecretValueSecret)
			for _, k := range []string{"delete_after_sec", "clear_after_sec"} {
				p[k].Minimum, p[k].Maximum = new(0.0), new(float64(model.SecretUseMaxDelay))
			}
		}),
	}, bind(src, useSecret))

	sdk.AddTool(s, &sdk.Tool{
		Name: "get_secret_otp",
		Description: "Get the current code of a TOTP secret: code, expires_in (seconds) and expires_at. Never the seed. " +
			"It needs the use action on the secret, not read, and the relay writes an audit entry (otp_show) with your name. " +
			"With fewer than 3 seconds left, the relay waits for the next code.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, secretOTP))

	s.AddReceivingMiddleware(hideReveal(src))
}

func listSecrets(ctx context.Context, t *apiclient.Target, in listSecretsInput) (*sdk.CallToolResult, any, error) {
	c, team, err := teamOf(ctx, t, in.Team)
	if err != nil {
		return nil, nil, err
	}
	list, err := c.Secrets(ctx, team)
	if err != nil {
		return nil, nil, err
	}
	out := make([]secretView, 0, len(list))
	for _, s := range list {
		out = append(out, secretView{Name: s.Name, Description: s.Description, Tags: s.Tags, Version: s.Version, Binary: s.Binary,
			ExpiresAt: s.ExpiresAt, UpdatedAt: s.UpdatedAt, Allowed: s.Allowed, Kind: s.Kind, TOTP: s.TOTP})
	}
	res, err := jsonResult(map[string]any{"secrets": out})
	return res, nil, err
}

func attachSecret(ctx context.Context, c *apiclient.Client, in attachSecretInput) (*sdk.CallToolResult, any, error) {
	if (in.Env == "") == (in.File == "") {
		return nil, nil, errors.New("give env or file, not both and not neither")
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	ref := model.SecretRef{Secret: in.Secret, Version: in.Version, Env: in.Env, File: in.File}
	refs := slices.DeleteFunc(slices.Clone(b.Secrets), func(r model.SecretRef) bool {
		return (ref.Env != "" && r.Env == ref.Env) || (ref.File != "" && r.File == ref.File)
	})
	refs = append(refs, ref)
	nb, err := c.PutDenSecrets(ctx, apiclient.NodeRef(n), b.ID, refs)
	if err != nil {
		return nil, nil, err
	}
	target := "env " + in.Env
	if in.File != "" {
		target = "file " + model.SecretsDir + "/" + in.File
	}
	res, err := jsonResult(map[string]any{
		"den":     nb.Name,
		"secrets": nb.Secrets,
		"note":    fmt.Sprintf("Secret %s is attached as %s. It applies on the next start of the den.", in.Secret, target),
	})
	return res, nil, err
}

func revealSecret(ctx context.Context, t *apiclient.Target, in revealSecretInput) (*sdk.CallToolResult, any, error) {
	c, team, err := teamOf(ctx, t, in.Team)
	if err != nil {
		return nil, nil, err
	}
	s, err := c.GetSecret(ctx, team, in.Secret)
	if err != nil {
		return nil, nil, err
	}
	if !slices.Contains(s.Allowed, model.ActionRead) {
		return nil, nil, fmt.Errorf("you may not read secret %s. Use attach_secret_to_den or use_secret_in_den to give it to a den", in.Secret)
	}
	v, err := c.RevealSecret(ctx, team, in.Secret, in.Version)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(v)
	return res, nil, err
}

func secretOTP(ctx context.Context, t *apiclient.Target, in secretOTPInput) (*sdk.CallToolResult, any, error) {
	c, team, err := teamOf(ctx, t, in.Team)
	if err != nil {
		return nil, nil, err
	}
	o, err := c.SecretOTP(ctx, team, in.Secret)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(map[string]any{"secret": o.Name, "version": o.Version, "code": o.Code, "expires_in": o.ExpiresIn, "expires_at": o.ExpiresAt})
	return res, nil, err
}

func useSecret(ctx context.Context, c *apiclient.Client, in useSecretInput) (*sdk.CallToolResult, any, error) {
	if in.Path != "" && in.Action != model.SecretUseFile {
		return nil, nil, errors.New("path works only with action file")
	}
	if in.DeleteAfterSec != 0 && in.Action != model.SecretUseFile {
		return nil, nil, errors.New("delete_after_sec works only with action file")
	}
	if in.ClearAfterSec != 0 && in.Action != model.SecretUseClipboard {
		return nil, nil, errors.New("clear_after_sec works only with action clipboard")
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectSend)
	if err != nil {
		return nil, nil, err
	}
	r, err := c.UseSecretInDen(ctx, apiclient.NodeRef(n), b.ID, model.SecretUseRequest{
		Secret: in.Secret, Team: in.Team, Action: in.Action, Path: in.Path, DeleteAfterSec: in.DeleteAfterSec, ClearAfterSec: in.ClearAfterSec, Value: in.Value,
	})
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(map[string]any{"den": b.Name, "result": r})
	return res, nil, err
}
