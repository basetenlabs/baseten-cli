package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("org identity-provider list-predefined", commandOrgIdentityProviderListPredefined)
	Register("org identity-provider create", commandOrgIdentityProviderCreate)
	Register("org identity-provider list", commandOrgIdentityProviderList)
	Register("org identity-provider describe", commandOrgIdentityProviderDescribe)
	Register("org identity-provider update", commandOrgIdentityProviderUpdate)
	Register("org identity-provider verify", commandOrgIdentityProviderVerify)
	Register("org identity-provider delete", commandOrgIdentityProviderDelete)
}

func commandOrgIdentityProviderListPredefined(ctx *CommandContext, flags *cmd.OrgIdentityProviderListPredefinedFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	predefined, err := cl.API().GetAccessPredefinedIdentityProviders(ctx)
	if err != nil {
		return fmt.Errorf("listing predefined identity providers: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(predefined)
		return nil
	}
	rows := make([][]string, 0, len(predefined.Items))
	for _, p := range predefined.Items {
		issuer := deref(p.IssuerUrl)
		if p.IssuerUrl == nil && p.IssuerUrlExample != nil {
			issuer = "yours, such as " + *p.IssuerUrlExample
		}
		rows = append(rows, []string{enumFromAPIValue(string(p.Kind)), p.Name, issuer})
	}
	ctx.OutputTable(TableOutput{Headers: []string{"KIND", "NAME", "ISSUER URL"}, Rows: rows})
	return nil
}

// orgIdentityProviderCustomKind is the --kind value for an identity provider
// that isn't predefined.
const orgIdentityProviderCustomKind = "custom"

// orgIdentityProviderJWKS returns where the JWKS flags say a custom provider's
// signing keys are, or nil when none is passed.
func orgIdentityProviderJWKS(ctx *CommandContext, flags cmd.OrgIdentityProviderJWKSFlags) (*managementapi.RequestIdentityProviderJwks, error) {
	passed := 0
	for _, set := range []bool{flags.JWKSDiscovery, flags.JWKSURL != "", flags.JWKSFile != ""} {
		if set {
			passed++
		}
	}
	switch {
	case passed > 1:
		return nil, cmd.NewErrUsagef("pass only one of --jwks-discovery, --jwks-url, and --jwks-file")
	case flags.JWKSDiscovery:
		return &managementapi.RequestIdentityProviderJwks{Type: managementapi.IdentityProviderJwksType_DISCOVERY}, nil
	case flags.JWKSURL != "":
		return &managementapi.RequestIdentityProviderJwks{Type: managementapi.IdentityProviderJwksType_EXPLICIT_URL, Url: &flags.JWKSURL}, nil
	case flags.JWKSFile != "":
		var raw []byte
		var err error
		if flags.JWKSFile == "-" {
			raw, err = io.ReadAll(ctx.Stdin)
		} else {
			raw, err = os.ReadFile(flags.JWKSFile)
		}
		if err != nil {
			return nil, cmd.NewErrUsagef("reading --jwks-file: %v", err)
		}
		var set struct {
			Keys *[]map[string]any `json:"keys"`
		}
		if err := json.Unmarshal(raw, &set); err != nil || set.Keys == nil {
			return nil, cmd.NewErrUsagef("--jwks-file must hold a JWK Set, a JSON object with a keys array")
		}
		// The server refuses private keys too, but checking here keeps them from leaving the machine.
		for i, key := range *set.Keys {
			for _, param := range []string{"d", "p", "q", "dp", "dq", "qi", "oth"} {
				if _, ok := key[param]; ok {
					return nil, cmd.NewErrUsagef("key %d in --jwks-file is a private key; pass only the public keys", i)
				}
			}
		}
		return &managementapi.RequestIdentityProviderJwks{Type: managementapi.IdentityProviderJwksType_INLINE, Keys: set.Keys}, nil
	default:
		return nil, nil
	}
}

// orgIdentityProviderConfig returns the predefined or the custom provider the
// flags pick, as `create` and `verify` take them.
func orgIdentityProviderConfig(
	ctx *CommandContext, kind, issuerURL string, jwksFlags cmd.OrgIdentityProviderJWKSFlags,
) (*managementapi.CreatePredefinedIdentityProviderConfig, *managementapi.CreateCustomIdentityProviderConfig, error) {
	jwks, err := orgIdentityProviderJWKS(ctx, jwksFlags)
	if err != nil {
		return nil, nil, err
	}
	if kind != orgIdentityProviderCustomKind {
		if jwks != nil {
			return nil, nil, cmd.NewErrUsagef("--jwks-discovery, --jwks-url, and --jwks-file are only for --kind custom")
		}
		predefined := &managementapi.CreatePredefinedIdentityProviderConfig{
			Kind: managementapi.PredefinedIdentityProviderKind(enumToAPIValue(kind)),
		}
		if issuerURL != "" {
			predefined.IssuerUrl = &issuerURL
		}
		return predefined, nil, nil
	}
	if issuerURL == "" {
		return nil, nil, cmd.NewErrUsagef("--kind custom requires --issuer-url")
	}
	if jwks == nil {
		jwks = &managementapi.RequestIdentityProviderJwks{Type: managementapi.IdentityProviderJwksType_DISCOVERY}
	}
	return nil, &managementapi.CreateCustomIdentityProviderConfig{IssuerUrl: issuerURL, Jwks: *jwks}, nil
}

// orgIdentityProviderKindAndIssuer returns the KIND and ISSUER URL a provider
// shows in text output.
func orgIdentityProviderKindAndIssuer(p managementapi.IdentityProvider) (string, string, error) {
	switch {
	case p.Predefined != nil:
		return enumFromAPIValue(string(p.Predefined.Kind)), deref(p.Predefined.IssuerUrl), nil
	case p.Custom != nil:
		return orgIdentityProviderCustomKind, p.Custom.IssuerUrl, nil
	default:
		return "", "", fmt.Errorf("identity provider %s is neither predefined nor custom", p.Id)
	}
}

func commandOrgIdentityProviderCreate(ctx *CommandContext, flags *cmd.OrgIdentityProviderCreateFlags) error {
	predefined, custom, err := orgIdentityProviderConfig(ctx, flags.Kind, flags.IssuerURL, flags.OrgIdentityProviderJWKSFlags)
	if err != nil {
		return err
	}
	if custom != nil && flags.Name == "" {
		return cmd.NewErrUsagef("--kind custom requires --name")
	}
	req := managementapi.CreateIdentityProviderRequest{Predefined: predefined, Custom: custom}
	if flags.Name != "" {
		req.Name = &flags.Name
	}
	if flags.Description != "" {
		req.Description = &flags.Description
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	provider, err := cl.API().PostAccessIdentityProviders(ctx, req)
	if err != nil {
		return fmt.Errorf("creating identity provider: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(provider)
		return nil
	}
	ctx.Logf("Created identity provider %s\n", provider.Name)
	ctx.OutputLine(provider.Id)
	return nil
}

func commandOrgIdentityProviderList(ctx *CommandContext, flags *cmd.OrgIdentityProviderListFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	var params managementapi.GetV1AccessIdentityProvidersParams
	switch flags.Kind {
	case "":
	case orgIdentityProviderCustomKind:
		providerType := managementapi.IdentityProviderType_CUSTOM
		params.Type = &providerType
	default:
		kind := managementapi.PredefinedIdentityProviderKind(enumToAPIValue(flags.Kind))
		params.PredefinedKind = &kind
	}
	var providers []managementapi.IdentityProvider
	for {
		page, err := cl.API().GetAccessIdentityProviders(ctx, params)
		if err != nil {
			return fmt.Errorf("listing identity providers: %w", err)
		}
		providers = append(providers, page.Items...)
		if !page.Pagination.HasMore || page.Pagination.Cursor == nil {
			break
		}
		params.Cursor = page.Pagination.Cursor
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.OrgIdentityProviderList{Items: normalizeJSONSlice(providers)})
		return nil
	}
	if len(providers) == 0 {
		ctx.LogLine("No identity providers found.")
		return nil
	}
	rows := make([][]string, 0, len(providers))
	for _, p := range providers {
		kind, issuer, err := orgIdentityProviderKindAndIssuer(p)
		if err != nil {
			return err
		}
		rows = append(rows, []string{p.Id, p.Name, kind, issuer, p.CreatedAt.UTC().Format(time.RFC3339)})
	}
	ctx.OutputTable(TableOutput{
		Headers: []string{"ID", "NAME", "KIND", "ISSUER URL", "CREATED"},
		Rows:    rows,
	})
	return nil
}

// orgIdentityProviderIDByName looks up the ID of the identity provider with
// this name, or else of this predefined kind (github-actions), since a
// provider's default name is a display name.
func orgIdentityProviderIDByName(ctx context.Context, api *managementapi.Client, name string) (string, error) {
	page, err := api.GetAccessIdentityProviders(ctx, managementapi.GetV1AccessIdentityProvidersParams{Name: &name})
	if err != nil {
		return "", fmt.Errorf("looking up identity provider %q: %w", name, err)
	}
	// Names are unique in the organization, so the filter matches at most one.
	if len(page.Items) == 1 {
		return page.Items[0].Id, nil
	}
	kind := managementapi.PredefinedIdentityProviderKind(enumToAPIValue(name))
	if kind.Valid() {
		page, err = api.GetAccessIdentityProviders(ctx, managementapi.GetV1AccessIdentityProvidersParams{PredefinedKind: &kind})
		if err != nil {
			return "", fmt.Errorf("looking up identity provider %q: %w", name, err)
		}
		// A kind with a per-customer issuer can be added more than once.
		if len(page.Items) > 1 {
			return "", fmt.Errorf("multiple identity providers of kind %q; pass the name or ID instead", name)
		}
		if len(page.Items) == 1 {
			return page.Items[0].Id, nil
		}
	}
	return "", cmd.NewErrNotFound(fmt.Errorf("no identity provider named %q", name))
}

// resolveOrgIdentityProviderRef resolves --id or --name to an identity
// provider ID.
func resolveOrgIdentityProviderRef(ctx context.Context, api *managementapi.Client, ref cmd.OrgIdentityProviderRefFlags) (string, error) {
	if ref.ID != "" {
		return ref.ID, nil
	}
	return orgIdentityProviderIDByName(ctx, api, ref.Name)
}

func commandOrgIdentityProviderDescribe(ctx *CommandContext, flags *cmd.OrgIdentityProviderDescribeFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	id, err := resolveOrgIdentityProviderRef(ctx, cl.API(), flags.OrgIdentityProviderRefFlags)
	if err != nil {
		return err
	}
	p, err := cl.API().GetAccessIdentityProvidersIdentityProviderId(ctx, id)
	if err != nil {
		return fmt.Errorf("describing identity provider %s: %w", id, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(p)
		return nil
	}
	kind, issuer, err := orgIdentityProviderKindAndIssuer(*p)
	if err != nil {
		return err
	}
	ctx.Outputf("ID:               %s\n", p.Id)
	ctx.Outputf("Name:             %s\n", p.Name)
	ctx.Outputf("Description:      %s\n", deref(p.Description))
	ctx.Outputf("Kind:             %s\n", kind)
	ctx.Outputf("Issuer URL:       %s\n", issuer)
	if p.Custom != nil {
		var keys string
		switch jwks := p.Custom.Jwks; jwks.Type {
		case managementapi.IdentityProviderJwksType_DISCOVERY:
			keys = "discovered from the issuer"
		case managementapi.IdentityProviderJwksType_EXPLICIT_URL:
			keys = deref(jwks.Url)
		case managementapi.IdentityProviderJwksType_INLINE:
			count := 0
			if jwks.Keys != nil {
				count = len(*jwks.Keys)
			}
			keys = fmt.Sprintf("%d inline", count)
		default:
			return fmt.Errorf("identity provider %s has an unknown signing key source %q", p.Id, jwks.Type)
		}
		ctx.Outputf("Signing keys:     %s\n", keys)
	}
	ctx.Outputf("Created:          %s\n", p.CreatedAt.UTC().Format(time.RFC3339))
	return nil
}

func commandOrgIdentityProviderUpdate(ctx *CommandContext, flags *cmd.OrgIdentityProviderUpdateFlags) error {
	jwks, err := orgIdentityProviderJWKS(ctx, flags.OrgIdentityProviderJWKSFlags)
	if err != nil {
		return err
	}
	req := managementapi.UpdateIdentityProviderRequest{Description: flags.Description.APIOptional()}
	if flags.NewName != "" {
		req.Name = &flags.NewName
	}
	if jwks != nil {
		req.Custom = &managementapi.UpdateCustomIdentityProviderConfig{Jwks: *jwks}
	}
	if req == (managementapi.UpdateIdentityProviderRequest{}) {
		return cmd.NewErrUsagef("nothing to update; pass --new-name, --description, or a custom provider's --jwks-discovery, --jwks-url, or --jwks-file")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	id, err := resolveOrgIdentityProviderRef(ctx, cl.API(), flags.OrgIdentityProviderRefFlags)
	if err != nil {
		return err
	}
	provider, err := cl.API().PatchAccessIdentityProviders(ctx, id, req)
	if err != nil {
		return fmt.Errorf("updating identity provider %s: %w", id, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(provider)
		return nil
	}
	ctx.Logf("Updated identity provider %s\n", provider.Name)
	return nil
}

func commandOrgIdentityProviderVerify(ctx *CommandContext, flags *cmd.OrgIdentityProviderVerifyFlags) error {
	predefined, custom, err := orgIdentityProviderConfig(ctx, flags.Kind, flags.IssuerURL, flags.OrgIdentityProviderJWKSFlags)
	if err != nil {
		return err
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	verification, err := cl.API().PostAccessIdentityProvidersVerify(ctx, managementapi.VerifyIdentityProviderRequest{
		Predefined: (*managementapi.VerifyPredefinedIdentityProviderConfig)(predefined),
		Custom:     (*managementapi.VerifyCustomIdentityProviderConfig)(custom),
	})
	if err != nil {
		return fmt.Errorf("verifying identity provider: %w", err)
	}
	return outputOrgVerification(ctx, verification, "Identity provider")
}

// outputOrgVerification reports a verify endpoint's result, failing the
// command when the input isn't valid.
func outputOrgVerification(ctx *CommandContext, verification *managementapi.Verification, subject string) error {
	if ctx.JSON {
		ctx.OutputJSON(verification)
	}
	if !verification.Valid {
		if ctx.JSON {
			ctx.SuppressJSONError()
		}
		reason := deref(verification.Error)
		if reason == "" {
			reason = "no reason given"
		}
		return cmd.NewErrValidation(errors.New(subject + " isn't valid: " + reason))
	}
	if !ctx.JSON {
		ctx.LogLine(subject + " is valid")
	}
	return nil
}

func commandOrgIdentityProviderDelete(ctx *CommandContext, flags *cmd.OrgIdentityProviderDeleteFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	id, err := resolveOrgIdentityProviderRef(ctx, cl.API(), flags.OrgIdentityProviderRefFlags)
	if err != nil {
		return err
	}
	tomb, err := cl.API().DeleteAccessIdentityProviders(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting identity provider %s: %w", id, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(tomb)
		return nil
	}
	ctx.Logf("Deleted identity provider %s\n", tomb.Id)
	return nil
}
