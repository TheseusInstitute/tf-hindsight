// Package provider is the OpenTofu provider for Hindsight banks.
package provider

import (
	"context"
	"os"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/TheseusInstitute/tf-hindsight/internal/client"
)

// New returns the provider factory main serves.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &hindsightProvider{version: version} }
}

type hindsightProvider struct {
	version string
}

type providerModel struct {
	Endpoint   types.String `tfsdk:"endpoint"`
	APIKey     types.String `tfsdk:"api_key"`
	APIKeyFile types.String `tfsdk:"api_key_file"`
}

func (p *hindsightProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "hindsight"
	resp.Version = p.version
}

func (p *hindsightProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages Hindsight memory banks and their config overrides over Hindsight's HTTP API.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Description: "Base URL of hindsight-api, such as http://hindsight-api.example:8888. Falls back to HINDSIGHT_ENDPOINT.",
				Optional:    true,
			},
			"api_key": schema.StringAttribute{
				Description: "API key sent as a Bearer token. Falls back to HINDSIGHT_API_KEY. Conflicts with api_key_file.",
				Optional:    true,
				Sensitive:   true,
			},
			"api_key_file": schema.StringAttribute{
				Description: "Path of a file holding the API key; surrounding whitespace is trimmed.",
				Optional:    true,
			},
		},
	}
}

func (p *hindsightProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.Endpoint.IsUnknown() || cfg.APIKey.IsUnknown() || cfg.APIKeyFile.IsUnknown() {
		resp.Diagnostics.AddError("Provider configuration not known yet", "endpoint, api_key and api_key_file must be known at plan time.")
		return
	}
	endpoint := cfg.Endpoint.ValueString()
	if endpoint == "" {
		endpoint = os.Getenv("HINDSIGHT_ENDPOINT")
	}
	if endpoint == "" {
		resp.Diagnostics.AddAttributeError(path.Root("endpoint"), "No endpoint", "Set endpoint or HINDSIGHT_ENDPOINT.")
		return
	}
	if !cfg.APIKey.IsNull() && !cfg.APIKeyFile.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("api_key_file"), "Two API keys", "Set api_key or api_key_file, not both.")
		return
	}
	key := cfg.APIKey.ValueString()
	if f := cfg.APIKeyFile.ValueString(); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			// The error names the path only; the file's content is never echoed.
			resp.Diagnostics.AddAttributeError(path.Root("api_key_file"), "Cannot read the API key file", err.Error())
			return
		}
		key = strings.TrimSpace(string(b))
	}
	if key == "" && cfg.APIKey.IsNull() && cfg.APIKeyFile.IsNull() {
		key = os.Getenv("HINDSIGHT_API_KEY")
	}
	c := client.New(endpoint, key, nil)
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *hindsightProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{newBankResource, newBankConfigResource}
}

func (p *hindsightProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return nil
}

// clientFrom takes the configured client out of ProviderData; nil before
// Configure has run, which the framework does during validation.
func clientFrom(data any, diags interface{ AddError(string, string) }) *client.Client {
	if data == nil {
		return nil
	}
	c, ok := data.(*client.Client)
	if !ok {
		diags.AddError("Unexpected provider data", "The provider passed something other than its Hindsight client; this is a provider bug.")
		return nil
	}
	return c
}
