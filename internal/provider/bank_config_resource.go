package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/TheseusInstitute/tf-hindsight/internal/client"
)

// hindsight_bank_config: the per-bank overrides tofu manages, through
// GET and PATCH /v1/default/banks/{bank}/config. Keys it does not manage
// are reported in unmanaged_overrides and never written.
type bankConfigResource struct {
	client *client.Client
}

type bankConfigModel struct {
	ID                 types.String `tfsdk:"id"`
	BankID             types.String `tfsdk:"bank_id"`
	Overrides          types.Map    `tfsdk:"overrides"`
	UnmanagedOverrides types.Map    `tfsdk:"unmanaged_overrides"`
}

func newBankConfigResource() resource.Resource { return &bankConfigResource{} }

func (r *bankConfigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_bank_config"
}

func (r *bankConfigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A bank's config overrides (HindsightConfig._CONFIGURABLE_FIELDS: retain_mission, observations_mission, reflect_mission, retain_custom_instructions, entity_labels and the rest). The bank must exist.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Same as bank_id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"bank_id": schema.StringAttribute{
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"overrides": schema.MapAttribute{
				Required:    true,
				ElementType: types.StringType,
				Description: "Config key to its value as JSON text: write each value with jsonencode(). A key removed from the map is cleared on the bank (PATCH with null). Read compares by JSON value, so formatting never shows as a diff, and a value changed in the control panel shows as a change back.",
			},
			"unmanaged_overrides": schema.MapAttribute{
				Computed:      true,
				ElementType:   types.StringType,
				Description:   "Every other override stored on the bank, as canonical JSON text. Never written; shown so an edit made outside tofu is visible.",
				PlanModifiers: []planmodifier.Map{mapplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *bankConfigResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *bankConfigResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg bankConfigModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.Overrides.IsUnknown() || cfg.Overrides.IsNull() {
		return
	}
	for k, v := range cfg.Overrides.Elements() {
		if err := validateKey(k); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("overrides").AtMapKey(k), "Non-canonical override key", err.Error())
			continue
		}
		s, ok := v.(types.String)
		if !ok || s.IsUnknown() {
			continue
		}
		if s.IsNull() {
			resp.Diagnostics.AddAttributeError(path.Root("overrides").AtMapKey(k), "Null override", fmt.Sprintf("overrides[%q] is null; leave the key out to clear it.", k))
			continue
		}
		if err := validateValue(k, s.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("overrides").AtMapKey(k), "Invalid override", err.Error())
		}
	}
}

func toGoMap(ctx context.Context, m types.Map, diags *diag.Diagnostics) map[string]string {
	out := map[string]string{}
	if m.IsNull() || m.IsUnknown() {
		return out
	}
	diags.Append(m.ElementsAs(ctx, &out, false)...)
	return out
}

func fromGoMap(m map[string]string, diags *diag.Diagnostics) types.Map {
	v, d := types.MapValueFrom(context.Background(), types.StringType, m)
	diags.Append(d...)
	return v
}

// requireBank refuses to write config to a missing bank: a PATCH to a
// missing bank creates it, and creating banks is hindsight_bank's job.
func (r *bankConfigResource) requireBank(ctx context.Context, bank string, diags *diag.Diagnostics) bool {
	_, err := r.client.GetConfig(ctx, bank)
	if errors.Is(err, client.ErrNotFound) {
		diags.AddError("No such bank", fmt.Sprintf("Bank %q does not exist. Create it with hindsight_bank and depend on it.", bank))
		return false
	}
	if err != nil {
		diags.AddError("Reading bank config failed", err.Error())
		return false
	}
	return true
}

func (r *bankConfigResource) write(ctx context.Context, bank string, prior, planned map[string]string, diags *diag.Diagnostics) types.Map {
	if !r.requireBank(ctx, bank, diags) {
		return types.MapNull(types.StringType)
	}
	res, err := r.client.PatchConfig(ctx, bank, buildPatch(prior, planned))
	if err != nil {
		diags.AddError("Updating bank config failed", err.Error())
		return types.MapNull(types.StringType)
	}
	_, unmanaged, err := reconcile(planned, res.Overrides)
	if err != nil {
		diags.AddError("Reading bank config failed", err.Error())
		return types.MapNull(types.StringType)
	}
	return fromGoMap(unmanaged, diags)
}

func (r *bankConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan bankConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	planned := toGoMap(ctx, plan.Overrides, &resp.Diagnostics)
	plan.UnmanagedOverrides = r.write(ctx, plan.BankID.ValueString(), nil, planned, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = plan.BankID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *bankConfigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state bankConfigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	res, err := r.client.GetConfig(ctx, state.BankID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading bank config failed", err.Error())
		return
	}
	// After an import the managed set is empty (ImportState), so every
	// override on the bank reads as unmanaged and the first plan only adds
	// the configured keys. A null map is treated the same way.
	managed, unmanaged, err := reconcile(toGoMap(ctx, state.Overrides, &resp.Diagnostics), res.Overrides)
	if err != nil {
		resp.Diagnostics.AddError("Reading bank config failed", err.Error())
		return
	}
	state.ID = state.BankID
	state.Overrides = fromGoMap(managed, &resp.Diagnostics)
	state.UnmanagedOverrides = fromGoMap(unmanaged, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *bankConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state bankConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	prior := toGoMap(ctx, state.Overrides, &resp.Diagnostics)
	planned := toGoMap(ctx, plan.Overrides, &resp.Diagnostics)
	plan.UnmanagedOverrides = r.write(ctx, plan.BankID.ValueString(), prior, planned, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = plan.BankID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *bankConfigResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state bankConfigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	managed := toGoMap(ctx, state.Overrides, &resp.Diagnostics)
	if len(managed) == 0 {
		return
	}
	bank := state.BankID.ValueString()
	// A PATCH to a missing bank creates it (MemoryEngine.update_bank_config
	// calls _ensure_bank_exists), so a bank that is already gone is left
	// gone. A 404 from the PATCH itself means the config API is disabled
	// (HINDSIGHT_API_ENABLE_BANK_CONFIG_API) and is reported.
	if _, err := r.client.GetConfig(ctx, bank); errors.Is(err, client.ErrNotFound) {
		return
	} else if err != nil {
		resp.Diagnostics.AddError("Reading bank config failed", err.Error())
		return
	}
	// Clears only the managed keys; DELETE .../config would clear every
	// override, including ones another writer owns.
	if _, err := r.client.PatchConfig(ctx, bank, clearPatch(managed)); err != nil {
		resp.Diagnostics.AddError("Clearing bank config failed", err.Error())
	}
}

// ModifyPlan predicts unmanaged_overrides on an update: the stored
// unmanaged keys minus any the plan now manages. Keeping the prior value
// would make tofu reject the apply as inconsistent whenever a key moves
// from unmanaged to managed, as it does on the first apply after import.
func (r *bankConfigResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state bankConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	target := path.Root("unmanaged_overrides")
	if plan.Overrides.IsUnknown() || plan.BankID.IsUnknown() || !plan.BankID.Equal(state.BankID) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, target, types.MapUnknown(types.StringType))...)
		return
	}
	planned := toGoMap(ctx, plan.Overrides, &resp.Diagnostics)
	left := map[string]string{}
	for k, v := range toGoMap(ctx, state.UnmanagedOverrides, &resp.Diagnostics) {
		if _, ok := planned[k]; !ok {
			left[k] = v
		}
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, target, fromGoMap(left, &resp.Diagnostics))...)
}

// ImportState starts with no managed keys: every override already on the
// bank reads as unmanaged, and the first plan writes only the keys the
// configuration names. Importing never plans to clear anything.
func (r *bankConfigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("bank_id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("overrides"), map[string]string{})...)
}
